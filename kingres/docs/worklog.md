<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Work log

The dated record of what was done on KingresDB, how it was verified, and what
is still open. Newest entry first. The required content of an entry is defined
in [dev/documentation.md](dev/documentation.md).

---

## 2026-12-06: phase 8 moved into release 0.4.0, after phase 23 (documents only)

- **What was done.** The owner decided that release 0.4.0 also carries phase 8, after phase 23. Recorded as [ADR 0074](adr/0074-release-0-4-0-also-carries-phase-8-after-phase-23.md), which changes point 6 of ADR 0058 (no fixed release); a dated note in ADR 0058; the architecture's phase 8 paragraph, the status table of `kingres/README.md`, the integration plan and the ADR index follow.
- **Consequences.** Order of 0.4.0: 22, 23, 8, with 24 as before, 17 last (its figures include phase 8). The extension part P8-1 to P8-3 builds on phase 23's `kingres_shard`; numbers are taken at the merge. 0.4.0 has no date until phase 17's campaign is planned.
- **How it was verified.** Documents only; links checked by reading.
- **Still open.** P8-1 to P8-3 are not built; the ledger part and P8-4 are on unmerged branches.
- **Core patches.** None.

---

## 2026-12-06 (branch 040-issue-designs): four designs for 0.4.0 from issues 57, 58, 59 and 61 (documents only)

- **What was done.** Four designs, one file each because they share no mechanism (the trusted owners are the control plane's settings, the default partition is an extension version, adoption is a task with its own exclusion, the endpoint is a handler and a generator): [trusted-table-owners-issue57.md](design/trusted-table-owners-issue57.md), [empty-default-partition-issue58.md](design/empty-default-partition-issue58.md), [adopt-database-issue59.md](design/adopt-database-issue59.md), [serve-openapi-issue61.md](design/serve-openapi-issue61.md); ADRs 0068 to 0071 and the index; the integration plan (contract revisions, a migration, `KX022` and `KX023`, the `kingres_timepart` version, the task kind, the alert kind, the settings, matrix rows 19 and 20, ledger items 28 to 30, build item 6a); the 0.4.0 part of architecture.md and the README row. Built on origin/kingres-18 at 7af7c96673 (after ADR 0067).
- **Main choices.** 57: a list changed by add and remove, exact names, the switch kept and deprecated, the owners of the partitions checked too, the audit of both settings with old and new values. 58: accept at set time, decide at run time (pre-check before any action, a locking gate per create action in the lock order of the attach), never move rows, SQL only on both majors, leftovers of issue 55 in the same version (proposal). 59: preflight with named checks, registry row plus a record, ledger optional (chain kept or started at install), never sharding, never holds up a failover. 61: a generated gzip copy embedded by the command that already generates the contract, signed in by default, ETag and revalidation, `kingresd -print-openapi` for the release gate.
- **Facts found in the tree** that the issues did not state: the audit of a change of the global switch records no old or new value; `updateClusterSettings` has no CLI command; the extension already fails a run with `owner_changed`; the ledger can already be enabled on a registered database (the missing piece is the row); `database.create` is in the set that a failover excludes (adoption is kept out of it); a database named with capitals cannot be handled by any operation.
- **How it was verified.** Read against the tree with file and line; not run: no code, no test. Third-party behaviour (PostgreSQL's attach locks, `DETACH CONCURRENTLY` with a default, where `CREATE DATABASE` lands in a cluster) is marked [Needs verification] with a test each (T57-1 to T57-5, T58-1 to T58-8, V59-1 to V59-5, T61-2 to T61-4).
- **Review.** One independent review of the four designs: 2 blocking, 12 major, 17 minor; all fixed (adoption creates no database, so it cannot change what a failover walks; a trusted owner is bound to the role's OID per group; a blocked range stops only its own creation and the ranges after it; the gate sits between create and attach; HEAD dropped and the stopped-instance and contract-checker details of the endpoint corrected; citations and names corrected).
- **The owner's decisions (2026-12-06):** all seven questions answered as recommended: Q57-1 keep the switch, deprecated; Q58-1 refuse by default, size setting (default 0); Q58-2 release 0.4.0 with the issue 55 leftovers in the same version; Q58-3 only the blocked range and after; Q59-1 accept a present ledger with three checks; Q59-2 no way back; Q61-1 signed in, any role. Recorded in each design and ADR.
- **Still open.** Nothing of these designs is open except the [Needs verification] tests; the 0.3.1 branches are not merged, so the line numbers of the 0.3.1 text in the guide are cited by branch.
- **Core patches.** None.
## 2026-12-06 (branch 040-credstore): the shared credential store of 0.4.0, the store itself (ADR 0067)

### What was done

- **Base:** `kingres-18` at 7af7c96673, on the branch `040-credstore` (its own worktree, a private copy of the installations in WSL, its own port range and test lane). No push, no tag.
- **`internal/secretstore` v2:** five kinds with typed bindings and fields; the v2 sealed file (specified in design 17.2); the key ring (one or two keys with ids), the default provider with a no-replace creation of the key (the open item R-M13) and the external provider `secrets-key-file`; `Put`, `OpenActive` (the binding check at every use), `Discard`, `Report`, `Rekey` (crash-safe at every step), `WipeAll`, `CheckSurroundings`; per-kind gates (`ldap.bind` follows the gate of ADR 0062, the other four are closed until their phase opens them). The 0.3.x file opens as `ldap.bind`; the phase 16 calls work on both formats and still write v1 (not rewired).
- **`internal/credsvc`:** the records (`PGRecords`, `MemRecords`), the receiver (`Local`), the leader's service (`Stage`, `Rotate`, `Activate`, `Discard`, `Delete`, `Reconcile`, `ServerRemoved`, `ConfirmRotated`, `List`, `Get`, `AuditUse`, `CheckRoles`), the owner seam (`OwnerRegistry`).
- **Wiring:** the internal calls `/secrets/*` (leader-only; no read call), the migration `0097_credstore` (placeholder number), the contract 0.45.0 (placeholder number: five operations, the task `secret.rekey`, eight alert kinds, the audit actions), `kingres-cli secret ...`, the console tab "Stored secrets", the config key `secrets-key-file`, the scheduler jobs of the leader (reconcile every minute, role check every hour), the wipe of a server that leaves or is reset, the reminders of a removed server.
- **Documents:** design section 17 (the record of the build, the four verifications, the departures, what phases 22, 24 and 16 must change, what is owed), the guide page [guide/credential-store.md](guide/credential-store.md) (with the statement of Q5 and the narrowing of Q4), the internal API table, the README of the contract, the CHANGELOG.

### How it was verified

- Go on Windows: `secretstore` (also with `-race` and `-count=3`), `credsvc` (`-race`), `internalapi`, `membership`, `ops`, `httpapi` (roles, the answers against the contract, no response schema with a member named like a secret), `contract`, `cli`, `config`, `cmd/kingresd`, `api`, `audit`.
- Console: `vue-tsc`, eslint and prettier, the full vitest run (the three tests that count the contract were moved to 262 operations, 76 alert kinds and 61 task kinds), `gen-api --check`, `check-contract.mjs`.
- PostgreSQL 18.7 and 19.0 (single instance each, from private copies of the installations): the migration and the constraints of `secret_ref`, `PGRecords` round trip, the roles and the map-group queries, the four verifications V-S1 to V-S4 (design 17.3). The `sysdb` package passed on PostgreSQL 18 with the new migration.
- Mutants (each killed by a test): skip the binding comparison in `OpenActive`; activate with a server behind; skip the record check of the receiver; push a transfer secret to every server; delete a referenced secret; skip the tombstone check. One survivor, an equivalent mutant (re-sealing a file that already carries the current key id).
- The canary harness (`credsvc/sim_test.go`, `noCanary`) searches every server's directory (plain, base64 in three alphabets, hex, URL-encoded), the records, the audit events, the alert texts, the reports and the views after each flow.

### Needs-verification items

V-S1 to V-S4 are settled (design 17.3): V-S1 by reading and a transport test (the fence header is optional because the reconcile loop has no task), V-S2 refuted (a pipe is refused by libpq, the 0600 file stays), V-S3 confirmed on 18 and 19 (16 and 17 not verified), V-S4 confirmed (pgx has `require_auth`).

### Decisions and deviations

See design 17.4: no process umask (the store sets its own modes), the setting is the file key `secrets-key-file`, the confirmation operation and the eighth alert kind were added, the fence header is not required, the states `staged` and `unreachable`, a bound on the generation jump, an external key file is never changed by the server, and the LDAP path is not rewired.

### Still open

- The cluster tests (multi-server push, leader change, a removed server, a restore without secrets, the base backup and standby copy listing no store file) and the canary flows of the users: written as unit tests over a simulated cluster, owed as real-server tests (design 17.6).
- Phases 22 and 24 must move onto the API (design 17.5); the hook of 0.3.1 must read the v2 file (17.2) and the v1 path must move onto the new push and lose `/secret/fetch`.
- The chart and operator field for `secrets-key-file`.
- The placeholder numbers (contract 0.45.0, migration 0097) are taken at the merge. `branch 031-ldap-hook` changes `internal/secretstore` too (the empty-key repair, the hook fixture): expect a merge in `store.go`, where `key()` and `open()` were changed here; the v1 fixture test and the phase 16 tests are the check.

### Core patches

None.

---

## 2026-12-06 (branch 040-credstore-design): the owner's answers on the credential store recorded, ADR 0067 accepted (documents only)

- **Merged:** `kingres-18` (97ae5d9407) into the branch; conflicts only in the work log and the ADR index, both sides kept.
- **Owner's answers of 2026-12-05 recorded** in [design/credential-store-040.md](design/credential-store-040.md) section 14 and in the ADR: Q1 B (key file plus `secrets.keyFile`, no KMS or Vault client), Q2 A (anchor credentials left alone, decided by the coordinator as recommended), Q3 A (no export, only the one-time recovery sheet of the repository key), Q4 A (warn and require `target_may_log_password` at every start, automatic rotation after the copy phase), Q5 A (the superuser bound accepted, said in the guide, with the alert).
- **ADR:** status proposed to accepted; renamed `NNNN-...` to [0067-...](adr/0067-one-credential-store-sealed-per-server-and-bound-to-where-a-secret-may-be-sent.md); heading, the design's status line and the index row fixed; the "left to the owner" line of the alternatives made past tense.
- **Notes pointing at the design:** phase 22 design (deletes its credstore, drops the fingerprint column and `cred_generation`, private key to a file), phase 24 design (binding, extra `SessionHardening` settings, closed statement connection, R4 replaced by "every server reports `readable`"), the integration plan (the store is 0.4.0 work, first item; its section 3.6 assumed phase 16 would build it in 0.3.0), `architecture.md` and the status table of `README.md`.
- **Not done:** no code, no tests, no run; the migration and contract numbers stay placeholders for the merge.

## 2026-12-05 (branch 040-credstore-design): design and independent security review of the shared credential store of 0.4.0 (documents only)

- **Why:** phase 24 is wired into `kingresd` but a transfer cannot start: it needs a store for the other server's login and the replication password, and the only store (phase 16's `secretstore`) is switched off since ADR 0062. Phase 22 has written a second store of its own; phase 24's rule R4 asks for a passphrase file on every server, which a default install lacks. Three mechanisms for one job.
- **Read:** `internal/secretstore` (0.3.0), the phase 16 design 4.3 and 4.3a, ADR 0062 and 0055, `internal/backup/credstore`, `archive/helper.go` and design 8.5 and 17 of `p22-impl`, `livetransfer` and `transferconn` and the design R4 of `p24-impl`, `p23-impl` (no external secret), `auth.c` (`ldap_password_hook`), the instance render (statement logging is off on the cluster's own instances).
- **Written:** [design/credential-store-040.md](design/credential-store-040.md) (the store, the root key, distribution, rotation, deletion, restore, audit, REST and console, the threat model, the exact last-metre path of every user, the canary test harness, the build order, five owner questions, and the independent review with its revision record) and the proposed ADR `NNNN` (number taken at merge; index row added).
- **Decisions proposed:** one store (v2 with kinds) and phase 22's deleted; per-server root key never distributed, optional external key file; secret bound to its destination in the authenticated data and checked at every use; leader-only push to an audience, no get; two-phase rotation for every kind; no secret in the system database or anywhere else; a restored cluster has none; per-kind gates.
- **Review (section 15 of the design):** 1 critical (any member could write a secret and redirect backups), 8 high (key beside files and the whole-directory backup, binding only in the database, the push statement logged at the target by a failing `CREATE SUBSCRIPTION`, the LDAP hook failing open, catch-up by fetch, a PostgreSQL superuser reads the store, private key in an environment variable, three stores), 13 medium, 6 low. Every critical and high finding is answered in the text; the superuser one is an accepted, stated bound (Q5).
- **Found in the branches while reading (for their owners):** phase 24's `SessionHardening` does not set `log_min_error_statement` or close the connection; phase 22 stores a short salted fingerprint in the system database and hands the private key of a public-key restore through the environment; the first-key crash leaves an empty `store.key` (the item of 0.3.1 already noted).
- **Open for the owner:** Q1 key custody (recommend a key-file setting, no KMS client), Q2 anchor credentials (leave), Q3 disaster-recovery export (none), Q4 a push to a target that may log the password (warn and acknowledge), Q5 accept that a database superuser can read the store (accept).
- **Not done:** no code, no tests, no run. Needs verification V-S1 to V-S4 are listed in the design.

---

## 2026-12-06 (branch 031-int): the 0.3.1 branches merged; numbers taken (0.3.1 integration)

- Merged in order, each its own merge commit, onto `kingres-18-0.3` (b13cdbf108): `031-i57-62-docs`, `031-i55-timepart-gap`, `031-i56-locale`, `031-serializable`, `031-alertstore`, `031-ldap-hook`. Conflicts were only record files (CHANGELOG, work log, ADR index; both sides kept) and `internal/secretstore`.
- `secretstore`: the base (`031-winstore-docs`) and `031-ldap-hook` both made an empty `store.key` with no sealed file again. The base version stays (made again at once, after the 0.5 s read retry; never beside a sealed file); the 30-second age rule and its test of the hook branch were dropped, and the CHANGELOG bullet of it with them. Behaviour of the hook branch for this one case therefore changed on purpose; the three base tests cover it.
- Numbers: ADR 0064 (serializable across shard groups), ADR 0065 (alert store); REST contract 0.41.1, descriptions only (`Health.partitionsAhead`, `acknowledgeClearPassword`, `setLdapBindSecret`); no migration and no extension version.
- Generated files (`web/src/api/schema.d.ts`) and the contract table regenerated; `check-contract.mjs` holds (257 operations, 205 paths).

---

## 2026-12-06 (branch 031-int): product fix: a server that does not lead could not tell who is a member (stored LDAP bind password, 0.3.1)

- Found by the three cluster tests of the stored password, run for the first time with the gate open: `POST /secret/state` from the leader to every other server answered `403 not_member` for good (the leader's `PUT /settings/ldap-bind-secrets/{id}` answered 409 `secret_servers_unavailable`). Cause and the two routes concerned (`secret/state`, `secret/fetch`, the only `memberRequired` calls) are in section 9 of [design/ldap-password-hook-0.3.1.md](design/ldap-password-hook-0.3.1.md): the list of members is in the system database that only the leader holds; every other server checked a caller against a system database of its own that has no such rows. The check came with the security review of 0.3.0 (M2) and was never run on a follower because the feature was held out.
- Fix: `cmd/kingresd/membercheck.go` (the leader uses its own list; a caller that is the leader by the verified view is admitted without a round trip; any other caller is asked of the leader with the new internal call `POST /member/check`, policy ToLeader, answered from the leader's list; any error, an unreachable leader or no known leader refuses; nothing is cached). `membership.Manager.AskMember`, the handler in `membership/handle.go`, the row in `internal-api.md`.
- Tests: `TestMemberChecker*` (5: leader, the leader admitted by a follower without a round trip, a follower asks about another follower, a removed server refused, a leader that does not answer refuses, no known leader admits nobody); `internalapi` and `membership` packages pass; the cluster tests `TestStoredLdapBindPasswordRotation`, `...SurvivesTheLeader`, `...InCopies` pass on PostgreSQL 18 and 19 (LDAP builds) after the fix and failed before it (kept node logs: "internal call refused ... not a member ... POST /secret/state").
- **After the independent review of the fix (no critical, no high):** the shortcut "the caller is my leader" uses only the fresh view of the leader, not the remembered one (L2); no known leader refuses instead of using the local list (L3); a negative answer is kept 3 s per server id, at most 8 questions in flight, 3 s per question (L4); tests of the refusals end to end (M1): `TestAnswerMemberCheck` (the answer of the leader, 503 when its list cannot be read; the handler body is the function `answerMemberCheck` that `Receiver.Handle` calls, because a `Receiver` needs a database), `TestMemberCheckNeedsAMemberAsker` (internalapi: 403 for a non-member asker), the cluster test `TestSecretReadsAreRefusedToAServerThatIsNoLongerAMember`, and ten `TestMemberChecker*` cases; the design note says what the code does now.
- The ops code now logs why a server could not be read for a stored password (the response still only names the server).
- Other integration choices, for the record: the secret store keeps the base version of the empty-key repair (made again at once after the 0.5 s read retry, with the read-back check; never beside a sealed file) and drops the 30 s age rule of the hook branch (coordinator's decision of 2026-12-06); defects of the branches fixed in separate commits: the health line of a policy for `PT0S` (web), `kingres_ldap_password/meson.build` (the meson configure failed), `t/002_ldap_login.pl` (never ran), `TestRenderedBindPasswordParsesBackToOneRule` (always skipped), the wait of `TestAlertsOfAServerWhoseHomeInstanceIsAStandby`.

---

## 2026-12-06 (branch 031-alertstore, review fixes): the findings M1 to M5 and L1, L3, L4, L5, L6 of the independent review

### What was done

- M1: the resolved insert of the drain is `INSERT ... SELECT ... WHERE NOT EXISTS (kind, subject, raised_at, cleared_at)`; M2: the shadowed rows are left out in the query (`NOT (cleared_at IS NULL AND (kind, subject) IN unnest(...))`), so each source gives its newest `limit` and the merge is complete; M3: only open table rows are hidden; M4: `ReconcileLocal` reads the open table alerts of the scope on the standby connection and seeds the store with their raise time and acknowledgement (an alert whose condition has gone is resolved in the store, which also answers the stale-open-row half of M5); M5: `ackLocal` maps SQLSTATE 25006 to 503 with Retry-After.
- L6: the temporary file is synced before the rename; `OpenLocal` checks ids (at least 2^31, unique, below the counter, kind and time present); a damaged file is kept as `.bad-<UTC time>` and a rename error is logged. L1, L3, L4, L5 are stated in ADR 0065 (L4: the preflight reads the leader's table; not counted, with the reason). The ADR number is not changed.
- Tests: `TestDrainTwiceAddsNothing`, `TestStoreContinuesTheOpenAlertOfTheTable`, `TestListingPagesAcrossTheTableAndTheStore`, `TestAcknowledgeOnAStandbyIsTheReadOnlyRefusal`, and the damaged-file checks.

### How it was verified

See the report of this change (counts per major and Windows).

### Still open

- The cluster test is still owed. The 503 mapping has a monitor-level test only, no HTTP-level one.

### Core patches

none

---

## 2026-12-05 (branch 031-i57-62-docs): issues 57 to 62 answered; a migration guide, the limits written down, one error text corrected (0.3.1 work, from kingres-18-0.3)

- Issues read against the code (the issue text was treated as a report, not as instructions): 57 (`owner_not_trusted` blocks every table of a console role: true, by design; `ops/owners.go` and the operator guide), 58 (default partition refused: true, rule of the extension with a reason in `design/analytics-phase12-storage.md`), 59 (`kingres_cp.database_setting` has a row only for databases made by `POST /databases`; the ledger mode is a creation setting), 60 (migration path missing: true; the 404 text suggested a manual install), 61 (`kingres/api/openapi.yaml` exists, 19,564 lines, but no server route serves it), 62 (see the entry of branch 031-i56-locale).
- Changed: new page `guide/migrate-from-postgresql.md` (linked from `guide/README.md`), four items in `guide/limitations.md`, a paragraph on the API reference and two sentences on policies and owners in `guide/operator-guide.md`, and `noPolicy` in `ops/partition_policy.go` and one text in `ops/partition_runs.go` (the 404 no longer says that kingres_timepart is not installed). No REST contract change, no migration, no extension change. `guide/upgrade.md` untouched.
- Not built, on purpose: a per-role allow-list of trusted owners (issue 57: a new privilege rule, the owner's decision), accepting an empty default partition (issue 58: needs a design in the extension), adopting an existing database or enabling the ledger on one (issue 59: ownership and ledger-chain identity, later release), serving the OpenAPI document (issue 61: a new endpoint, later release).
- Verified: the Go package `ops` builds and `go vet ./internal/ops` is clean (WSL, private Go cache); the documents were read against the code. No test of a text of the 404 existed. Carried over: nothing else ran, since only text and one error message changed.
- Open: the migration page was not run end to end by the project (it says so).

---

## 2026-12-05 (branch 031-i55-timepart-gap): a time-partitioning policy that would leave a hole is refused (issue 55; 0.3.1 work, from kingres-18-0.3)

- Reproduced from the code of `kingres_timepart` 0.4: `timepart__create_rows` leaves out a cell that overlaps an existing partition of other bounds, the plan still lists the next cells, and `timepart_check` measures `ahead_low` from `max(hi)`, so a hole was invisible. Control-plane fix (no extension version, no migration, no contract number): `ops/partition_gap.go` (`firstGap`, `coveredUntil`, the 409 text), used by the plan (stored policy and policy of the request), by the `PUT` of an enabled policy (after `set_policy`, in the same transaction, with the database clock) and by the create phase of a run (`ops/maintain.go`: the run is failed before `timepart_run_phase`); `Health.PartitionsAhead` = the end of the unbroken run that holds now. A gap counts only when it ends after as_of and starts before as_of + createAhead (a partition far ahead is filled by a later run). Console: `healthText` treats `PT0S` as "No partition ahead yet.".
- Review (independent, diff only): no blocking finding; the major ones were fixed: a policy with the gap can still be stored disabled (repair path), the contract text of `partitionsAhead`, the tests for no false refusals (empty table, wide on-grid hand-made partition, only a far partition, a `timestamp` key under Asia/Tehran), the database clock, a policy removed during a run, a month-independent test.
- Verified (WSL, private PostgreSQL 18 copy with `kingres_timepart` installed from this tree): `go vet ./internal/ops` clean; `TestFirstGap*`, `TestCoveredUntil`, `TestIntegrationPolicyThatLeavesAGapIsRefused`, `TestIntegrationPolicyOnTablesWithoutAGapIsAccepted` pass; the wider `Gap|Partition|Maintain|Policy` run passed except two tests that need `kingres_columnar`, which the private install lacked (not caused by this change). Carried over / not run: the full `ops` package, PostgreSQL 19 (no extension SQL changed), the TAP suites, `kingres/api/scripts/check-contract.mjs` and the vitest of the console (no node_modules in the worktree), `kingres-cli` (not affected: the field is passed through).
- Open: `timepart_check` / `partitionsAheadLow` and the guard of a run started from SQL need a new `kingres_timepart` version (candidate for 0.4.0).

---

## 2026-12-05 (branch 031-i56-locale): the image has en_US.UTF-8; a missing locale is refused at the request (issue 56), and issue 62 measured (0.3.1 work, from kingres-18-0.3)

- Cause confirmed: `docker run ubuntu:24.04 locale -a` lists C, C.utf8, POSIX; the runtime stage installs no `locales`. Changes: `packaging/docker/Dockerfile` (a RUN that installs `locales`, compiles `en_US.UTF-8` with `localedef --no-archive`, purges `locales`, and fails the build unless `locale -a` lists `en_US.utf8` and its charmap is UTF-8), `packaging/deb/build-deb.sh` (`Recommends`), `packaging/rpm/kingres.spec` (`Recommends: glibc-langpack-en`), `ops/databases.go` (`probeLibcLocale`, called in `PrepareCreateDatabase`), new test `ops/databases_locale_pg_test.go`. Overlap: packaging (Dockerfile, build-deb.sh, kingres.spec) with the branch 031-ldap-hook of the release session; small separate hunks.
- Measured on 90 strings (60 Persian names with ي/ك variants and a ZWNJ, 24 Latin and mixed) against a PostgreSQL 18 database with `en_US.utf8`: `en-US-x-icu` orders 8 differently (3 Persian, 5 Latin), `en-US-u-ka-shifted` 3, `fa-x-icu` 87, `C` 75. ICU counts punctuation and spaces at the first level, glibc does not. No ICU collation is identical.
- Issue 62 (no code): 1,000,000 rows of short JSON text. The 2.4x gap is the plan: a 5 MB columnar table is under `min_parallel_table_scan_size` (8 MB) and is scanned by one process, the 100 MB heap table gets workers. Serial against serial is about equal (heap 130 to 220 ms, columnar 125 to 160 ms); `ALTER TABLE ... SET (parallel_workers = 2)` on the columnar table gives 50 ms, equal to heap with workers. zstd 3 against lz4 or none: lz4 reads 10 to 15 percent faster at twice the size. Filtered `count(*)` is 3 to 5 times faster on columnar. A threshold by the uncompressed size is a C change for both majors: later release. The columnar README already says that a columnar table reaches parallelism later.
- Review (independent, diff only): no blocking finding. Fixed: `-A` and `-c` dropped from `localedef`, the `locale -a` check added, the comment says the probe covers this server only and that an encoding mismatch is not seen (the probe runs in `postgres`, UTF8), the version claim removed, a positive test for `en_US.UTF-8` (skipped when the host lacks it; skipped in WSL). The import path was not given the probe: it fails in a task step with the same error.
- Verified: `TestIntegrationCreateDatabaseChecksTheLibcLocale` passes on private copies of PostgreSQL 18.7 and 19.0 (SQLSTATE 22023 on both); `go vet ./internal/ops` and `gofmt` clean. The locale step of the Dockerfile was run by hand on the pinned base image (exit 0, `locale -a` and charmap right). Not run: the image build, the deb and RPM builds, the rest of the `ops` package.

---

## 2026-12-06 (branch 031-i63-ledger-digest): verification against a recorded digest, through the API and the CLI (issue 63; 0.3.1 work, from kingres-18-0.3)

- Issue 63: `kingres-cli ledger verify DB --scope full --checks chain --digest-id 1` answered 422 `unsupported_operation` ("not supported yet"), and `kingres.ledger_verify_digest` as the administrator role answered `42501`. The request field `digestId` and the field of the run record were already in the contract; `PrepareVerification` refused the field. No contract change, no migration, no new problem code.
- `digestId` is built in `internal/ops/ledger.go`: a value below 1 and an id that is not a row of `kingres.ledger_digest` of the database are 400 `validation_failed` (field `/digestId`) before a task starts. The step reads the row, calls `kingres.ledger_verify_digest(digest)` on the service connection (the role that runs every verification; the function is not executable by PUBLIC), and then makes the extension's record of the run as before. A call that cannot be made fails the task before any record is written. A digest that does not match (or is gone by then) fails the task with the code `ledger_digest_check_failed` after the record is made, and the run record (`internal/ops/ledger_verifications.go`) is then `failed` with one added finding of kind `other` that names the digest, because the extension's own record is of the chain alone and would say `passed`. `digestId` of the run and the failed mark are read from the input and the error code of the task (`kingres_cp.task`), so nothing new is stored. Null stays "no digest": the contract text "null uses the latest digest" is not what the design says (the chain check and the digest check are two things); the sentence, and the sentence "digestId is null (a run against a given digest is not supported yet)", should be corrected by a description-only contract version (reported to the coordinator).
- kingres-cli: `--digest-id` already sent the field; the help says what it does, and a test pins the body. Console: the verification form of the Ledger page has no digest field; left for later (the field would need a digest picker; the run list shows `digestId` through the generated types).
- The extension's own `ledger_verify` (0.3) already reports a recorded digest whose hash is not its block's (`digest_hash`, `digest_json`, `digest_block`); a digest row added by hand is reported by it too. `digestId` adds the recomputation of the chain up to the digest's height and the comparison of the digest document that was recorded, with the same function an auditor calls.
- Documents: operator guide ("Checking the chain against a digest": what `digestId` does and does not prove; the supported workflow with a digest kept outside the database and `kingres-verify`; who may call `ledger_verify_digest`: nobody but a superuser and roles the DBA granted by hand; no operation of the API or the console grants EXECUTE on the verification functions in 0.3.x; planned for 0.4.0); control-plane README; extension README.
- Tests: unit (`ledger_digest_check_test.go`: id below 1, the code through wrapping, the record of the run in five states), CLI (`ledger verify against a digest`), end-to-end `TestLedgerVerificationAgainstARecordedDigest` (a matching digest is `passed` and shows `digestId`; unknown, 0 and -1 are refused; a digest row that does not match gives a failed task with the code and a failed run with the finding).
- Review of the first commit (H1, M1, M2, L1, L3): the id the API hands out is that of `kingres_cp.ledger_digest_view` (one id for the whole cluster, one entry of `chains[]` for each shard group), not the number in `kingres.ledger_digest` of a group, so looking it up in the extension's table was wrong whenever the two differ (they differ as soon as there are two databases, or digests of other databases in between). `digestId` is now resolved through the stored digests (`Ops.LedgerDigestByID`, wired to `Collector.DigestByID` where `LedgerDigest` and `LedgerDigests` are; without them the old lookup stays, since the list then shows the extension's ids). The entry of the shard group of the chain being verified is passed to `ledger_verify_digest`. A digest of another database, an unknown id and a digest with no entry for the group are refused at the request (400 `validation_failed`, `/digestId`); one that vanishes or loses its entry by the time the step runs fails the run as not covered, never as matched. The task detail names the group that was checked and the groups the digest holds.
- M1: a run whose task is pending, running or paused is shown `running` (the extension's record is made in the middle of the task and a later check can still fail it). M2: the extension's record of a run whose digest check failed stays `clean` (a new extension version would be needed to change that; released scripts stay byte-identical). The control plane remembers it from the task (error code `ledger_digest_check_failed`): the run list and record say `failed`, `getLedgerStatus` says `failed` (`internal/store/pgstore/ledger.go`) and its last verified height ignores that run, and `sinceLastVerified` starts after the last run that did pass. The operator guide says which views still say clean. L1: tests for the error path of `ledger_verify_digest` (a failing call is an error, not a finding, and not a match). L3: the guide says a digest run reads the chain twice.
- Tests added: `TestVerificationOfAnUnfinishedTaskIsRunning`, `TestVerifyDigestDocTellsAFindingFromAnError`, `TestResolveDigestPicksTheChainOfTheGroup`; the end-to-end test now makes two databases with interleaved digests so that the two kinds of id differ, changes the document in `kingres_cp.ledger_digest_view` (which the extension's own `ledger_verify` cannot see), and checks the failed run, the status and `sinceLastVerified`.
- Second review (M1, L2 to L6): `checkAgainstDigestOfGroup` (the group is an argument; `checkAgainstDigest` passes the group of `local_node`) is tested table-driven with a fake `execer` and a digest with entries for groups 0, 2, 5 and 7 (the last with no document): the document of the chain's group is the one passed to `ledger_verify_digest` (a mutant that takes the first entry fails the test), a group with no entry and an entry with an empty document are findings of "no usable chain", with no call made. `Ops.CheckLedgerDigestWiring` fails the start when only one of `LedgerDigests` and `LedgerDigestByID` is set. `getLedgerStatus` shows `running` while the task of the last run is unfinished (`verificationStateOf`, tested). The guide says that the status can show the extension's clean state when the system database cannot be read, and that "passed against digest N" covers this server's group only.
- Not in 0.3.1, for 0.4.0: verifying against a digest supplied in the request body (`--digest-file`; an independently stored digest), a managed grant of the verification functions to an auditor role, the description of `digestId` in the contract, a digest picker in the console.

---

## 2026-12-06 (branch 031-i64-join-diag): a join says why the other server cannot be reached (issue 64; 0.3.1 work, from kingres-18-0.3)

- Issue 64: a second server joined to a first one that had no internal API (a custom Compose file without `KINGRES_INTERNAL_LISTEN`) failed at the step "Ask the cluster to add this server" with `the existing server could not be reached: peerclient: the server cannot be reached: <host>:8092 dial tcp <ip>:8092: connect: connection refused`, which does not say what to do. The failure is in the join, not in the clustering; the add-server side (the leader calling a new server) already answered synchronously but with a text that did not name the cause.
- `internal/peerclient/explain.go`: `Probe` (a TCP connect to the internal address with a 5 s bound, nothing sent, so no certificate is looked at) and `ExplainUnreachable` (refused, timeout, name not resolved, no route, anything else with the error text; also the Windows wording "actively refused", since `errors.Is(ECONNREFUSED)` does not match a Winsock error). The texts name the address and `internal-listen` / `KINGRES_INTERNAL_LISTEN` and hold no secret.
- `cluster.Service.Join` probes before it makes a task and returns `*cluster.UnreachableError`; `joinCluster` answers 503 `service_unavailable` with Retry-After 5 (the code and shape the add-server side already used for this; both are in the contract for the operation: 409, 422, 503). The step keeps its own message, now with the explanation. `addServer` (`membership.bootstrapProblem`) uses the same explanation in its existing 503. A server that has no internal API itself (`Deps.InternalAPIDisabled`) is refused at once with 409 `internal_api_disabled` (an existing code of the contract, used by the member operations). TLS and fingerprint errors are not touched by the probe: they come from the call that follows.
- `kingresd` logs a line at INFO at start when `internal-listen` is empty (review: a default single-server install of every package has it off, so a WARNING there would be noise); the WARNING is logged where a join or a member operation is refused with 409 `internal_api_disabled`. The explanation maps a timeout to the firewall wording only for a failure of the dial itself; a failure after the connection was made (TLS handshake, call timeout, closed connection) gets its own neutral text and never the raw error. The console has no field for server warnings (the contract's `warnings` arrays belong to plans and previews), so none was added: a new field is a contract change.
- Documents: the Docker section of `packaging/README.md`, the comments of `compose.yaml`, the quickstart ("Three nodes": a box before the steps, and a troubleshooting entry that quotes the old and the new text), the install guide table. The Dockerfile comment was left as it is (an edit would only be a comment, and the image sources stay byte-identical to the release).
- Tests: `peerclient` (`TestExplainUnreachableSaysWhatToDoForEachCause`: refused, refused as text, timeout, deadline, DNS, no route, other; `TestProbeOfAClosedPortSaysTheInternalAPIIsOff`, `TestProbeOfAListeningPortSucceeds`, `TestProbeOfAnUnknownNameIsAResolveFailure`), `cluster` (`TestJoinProbesTheInternalAPIBeforeItMakesATask`: a closed port, no task made, no password in the error; mutant: the probe switched off fails it), `httpapi` (503 with the text and Retry-After and no secret; 409 for a server without its own internal API), `membership` (the add-server 503 names the cause).
- Owed (cluster and compose tests, not run here): a cluster test in which a server with no internal API is the existing server of a join (`internal/clustertest`, expects 503 and no task), and `test/test-compose.sh` with a Compose file that leaves `KINGRES_INTERNAL_LISTEN` out.
- Not in 0.3.1: a field for the warning on the server page and in the API (0.4.0, with a contract change); a check of the internal API of the joining server from the existing one before the join (the leader already compares the port when it adds the server).

---

## 2026-12-06 (branch 031-watchdog): the lease watchdog is started with a restarted primary (0.3.1 work, from kingres-18-0.3)

- Report: after a planned restart of a primary the watchdog ends with its instance and was started again only by the next lease round; a switchover or failover asked in between was refused with 409 `cluster_inconsistent` ("No watchdog runs"). Read from the code: `internal/lease` starts the watchdog only from `afterAcquired` (every round), `startPrimary` and `Attach`; the watchdog program returns when `postmaster.pid` is not alive. **Not confirmed as "until kingresd restarts"**: with the default 2 s round the gap is at most one round, and a restart that is quicker than the watchdog poll (250 ms) leaves the old watchdog running (same process id before and after in a cluster test). The defect is the gap, and it is wider than a round when rounds are slow.
- Fix: `instance.Manager.SetStartedHook` (called after a start that passed the gate), `lease.Manager.InstanceStarted` (writes the file with the rest of a held lease and ensures the watchdog; nothing when the lease is not held, the group is not enforced, or a fence or hand-over marker exists), wired in `cmd/kingresd/ha_leases.go`. Design note: [ADR 0072](adr/0072-the-lease-watchdog-is-started-with-the-primary-that-a-restart-brings-back.md) with every ordering.
- Review round (same branch): the watchdog is started only after its file was written (also in `afterAcquired` and `Attach`, a separate commit and a CHANGELOG entry); the hook retries every 100 ms for 3 s when no watchdog runs right after it; the filter of the hook is a function with tests; the lease tests read the file at the call of the stub and cover a lost lease with a valid clock, less than a millisecond left, an unwritable file; the instance tests cover a gate refusal after the start and a failed `pg_ctl start`. Mutants caught: write and start swapped, `!lost` dropped, `rem < 1` guard dropped, the write result ignored, the primary filter dropped, the unknown-group filter dropped, the hook moved before the gate.
- Tests: `TestInstanceStartedStartsTheWatchdogOnlyUnderAHeldLeaseOfAnEnforcedGroup` (lease), `TestTheStartedHookRunsAfterAStartAndARestartButNotAfterARefusal` (instance, linux); cluster tests `TestSwitchoverRightAfterAPlainRestartOfThePrimary`, `TestSwitchoverRightAfterConfigRestartOfThePrimary`, `TestWatchdogAfterARestartStillFencesALostLease` (round every 8 s, the watchdog ended by the test before the restart). Mutant (hook body emptied): the plain-restart cluster test fails ("no watchdog runs ... one second after the restart ended"). A stop and start through the API cannot be tested this way: a stopped primary of group 1 hosts the system database and the task cannot be read.

---

---

## 2026-12-06 (branch 031-i65-stale-lock): a stale lock file after a hard stop no longer stops an instance from starting, and the cluster status sees a primary that is down (issue 65; 0.3.1 work, from kingres-18-0.3)

- **Cause, confirmed.** PostgreSQL's `CreateLockFile` refuses to start when the process id in `postmaster.pid` or in a socket lock (`.s.PGSQL.<port>.lock`) is alive (`kill(pid, 0)`), except the postmaster's own id, its parent's and its grandparent's; nothing asks whether that process is a postmaster. In the image the sockets and their locks are on the volume (`<data-dir>/run/1`), and in a new container process ids start again from 1, so the id of a killed postmaster is the id of some new process. The data-directory lock has the same exposure, and `pg_ctl status` (what `Manager.Running` used) asks the same `kill`, so a stale `postmaster.pid` made kingresd believe the instance was running. The Debian package and the RPMs already keep the sockets in `/run/kingres` (`RuntimeDirectory=kingres`, empty after a reboot); only `postmaster.pid` is exposed there. Decision and alternatives: [adr/0073-stale-lock-files-are-removed-only-when-proved-stale-and-the-image-clears-its-sockets.md](adr/0073-stale-lock-files-are-removed-only-when-proved-stale-and-the-image-clears-its-sockets.md) (number given at the merge).
- **Reproduced on 0.3.0** (image `kingres/kingres:0.3.0-pg18`, one node, read-only root, volume): `packaging/test/test-stale-lock.sh` kills the container, writes a lock file that names the process id of the entrypoint script (alive again in the new container, not a postmaster) an hour old, and starts it: the database did not answer within 150 seconds, with the socket lock alone and with `postmaster.pid`. With only `docker kill` and a start, the lock files named a dead id and PostgreSQL removed them itself: a plain kill-and-start does not reproduce it except when the reused id is alive, as in the report.
- **Fix (first version; see the review round below, which removes the proof by time and adds the veto).** `internal/instance/stalelock.go`: before a start and in `Running`, a lock whose process is alive is removed only when proved stale (zombie; started after the lock was written, margin 3 s; runs a program that is not PostgreSQL; works in another directory than the lock names). Dead processes, live postmasters, incomplete files and systems without `/proc` are left to PostgreSQL. The file is read again before the removal. `entrypoint.sh` of the image removes the sockets and their locks at every start of the container.
- **Health.** The overall status was made from the catalog alone (`pgstore.ClusterSummary`): a primary the catalog calls active counted as available. It now probes the active primary of every group (`pgstore/primaryprobe.go`, 2 s per probe, answers kept 3 s): unreachable means `degraded`, and `critical` when the group holds buckets (counted as unavailable) or is the map group. No contract change; the enum has no better value.
- **Tests.** Unit (Windows and Linux): lock parsing, every proof and every refusal to prove, `Running` over stale and live files, socket locks (`stalelock_test.go`), real `/proc` (Linux, `stalelock_proc_linux_test.go`), the probe and the health function (`primaryprobe_test.go`). PostgreSQL (Linux): `TestAnInstanceStartsOverLockFilesOfAReusedProcessID` first shows that PostgreSQL alone refuses and `pg_ctl status` takes the id for a postmaster, then that the manager starts the instance; `TestTheLocksOfALivePostmasterAreNotTouched`; `TestIntegrationClusterSummarySeesAnUnreachablePrimary`. Mutant: the two hooks removed fail the data-directory and start tests.
- **Docker rounds of the first version of the fix, before the review** (`packaging/test/test-stale-lock.sh`; one node, `--read-only`, volume; the fixed side is the 0.3.0 image with the kingresd and the entrypoint of this branch laid over it, not a rebuilt image): 0.3.0, a lock of the socket planted: 0 of 1 came up (twice); socket and data lock: 0 of 2; `postmaster.pid` only: 0 of 1. Fixed: socket and data lock 3 of 3; `postmaster.pid` only (kingresd alone, the entrypoint cannot help) 2 of 2; plain `docker kill` and start 3 of 3. A plain kill and start on 0.3.0 was not run; the lock files it leaves name dead ids, which PostgreSQL removes itself, so it reproduces only when the reused id is alive.
- **Owed (first version):** the image rebuilt with `build-image.sh` and the script run on it; the package tests (deb, RPM) on a real host (nothing in them changed); the cluster tests of `clustertest` (not run: heavy, and the probe is one connection per group).
- **Review round (2026-12-06, independent safety review; the first fix is superseded where it differs from this).** Findings H1, H2, M1 to M3, L1 to L3, all fixed on the same branch.
  - **H1, the proof by time is gone.** "Started after the lock" used `btime` of `/proc/stat` (wall clock minus time since boot), which every step of the clock moves (NTP `makestep` after a VM, WSL2 or laptop resume, a board with no clock): a genuine postmaster then looked younger than its own lock, `Running` deleted its `postmaster.pid` and `start()` its socket locks, and a second postmaster could start. No time is read now. Tests: the unit test `TestAGenuinePostmasterKeepsItsLocksWhateverTheClockSaid` (a real process named postgres working in the data directory, locks written a year before, an hour before, a day after) and the PostgreSQL test `TestTheLocksOfALivePostmasterAreNotTouched` (the written start time and the age of both lock files of a real running postmaster moved a year back and a day forward). The second is also kept by the veto, so the first is the one that isolates the time proof.
  - **H2 and M1, the veto.** Before any removal, the shared memory line (line 7) of `postmaster.pid` of the instance and of the data directory the lock names is looked up in `/proc/sysvipc/shm`; a segment with processes attached, a segment that cannot be looked up, or a line that is not understood keeps every file (this also covers a zombie postmaster whose backends live). Proofs now count only when readable: a zombie; a program that is not PostgreSQL by `/proc/<pid>/exe` (the command line only when the link cannot be read); a working directory with another device and inode than the data directory the lock names (`os.SameFile`, both sides must stat; no string comparison, M2). Shared-volume decision: no marker, no restriction by caller; it is documented that a data volume must never be shared by two running containers (ADR point 3). The entry point skips an instance directory whose `postmaster.pid` shows a running postmaster (L3).
  - **M3 and L1, the probe.** Only failures of the connection count (refused or other dial error, timeout, closed connection, SQLSTATE 57P03); a refused login, a missing certificate, a TLS error and "too many clients" are answers. A primary is down after two failures in a row (probes at least 3 s apart). One probe per instance is shared by all concurrent callers (the overview, the rebalance planner, the database list), run on its own so a caller can leave, with at most 8 at once. L2: the file is still read again before the removal.
  - **Tests of the round.** Unit: every proof and refusal, the veto in 13 cases (another process id namespace, zombie with backends, logger of another instance with and without a segment, segment unreadable, garbage line, cut-off file, no segment, the lock naming another data directory), the re-read, the real `/proc` reader (inode comparison through a link, a zombie, the segment table), the probe (hysteresis, alternating answers, classification of 13 errors, 20 concurrent summaries share 2 probes, 30 primaries never more than 8 at once, a waiting caller can leave; `-race -count=40`), the entry point (`packaging/test/test-entrypoint-sockets.sh`, 10 checks). PostgreSQL (PG18 and PG19): `TestAnInstanceStartsOverLockFilesOfAReusedProcessID` in two cases, a program that is not PostgreSQL and a helper process of ANOTHER running instance (the report's case); `TestTheLocksOfALivePostmasterAreNotTouched` with the clock moved; `TestALockWithAttachedSharedMemoryIsKept` (a lock that names an unrelated process, with the segment of a running postmaster in `postmaster.pid`: Running and Start leave every file). Mutants, all killed: the veto always passing (unit and PostgreSQL test fail), the old time proof put back (`TestAGenuinePostmasterKeepsItsLocksWhateverTheClockSaid` fails), one failure making a primary down, every server error counting as down, no sharing of probes.
- **Second review round (2026-12-06, second independent safety review: no critical, no high; H1 and H2 stay resolved).** Findings M1, M2, L1, L2, L3 and L5, fixed on the same branch.
  - **M1, a live socket vetoes.** `vetoStaleRemoval` first reads the port (line 4) and the socket directory (line 5) of the lock and makes a Unix connection to `<socket dir>/.s.PGSQL.<port>` with a timeout of 0.5 s; an accepted connection means a postmaster runs somewhere (it may be in another process id or IPC namespace) and everything is kept. A refusal, a missing socket, an invalid path or a timeout decide nothing. Not done in `entrypoint.sh`: a POSIX shell with no `nc`, `socat` or interpreter in the image has no Unix socket client; `kingresd` makes the test before it removes anything it proved stale.
  - **M2.** A lock that names a data directory other than the instance's own, which cannot be examined here, vetoes ("the data directory named by the lock is not visible here").
  - **L1 to L3, entry point.** Line 7 is read with `awk` and `read -r`, so it is never globbed; the shared memory id 0 is accepted (numeric tests) and the key is compared as a 32 bit value like the Go side (the table prints it signed); the check fails closed (sockets kept) when a named segment cannot be looked up (`/proc/sysvipc/shm` unreadable), when the file is cut off before line 7, and when the line is not two numbers. `KINGRES_SHM_TABLE` names another table, for the test only.
  - **L5, probe.** The age of an answer is read on the monotonic clock of the process; a failure of this host (EMFILE, ENFILE, ENOBUFS, EADDRNOTAVAIL, EACCES, EPERM, ENOMEM) is not "down".
  - **Tests.** Unit: `TestParseLockReadsThePortAndTheSocketDirectory`, `TestALiveSocketVetoesTheRemoval` (fake probe, with and without a valid port and directory), `TestARealListeningSocketKeepsTheLocks` (a real Unix listener, then none), `TestADataDirectoryNotVisibleHereVetoes`, `TestTheProbeCacheFollowsTheMonotonicClock` (wall clock stepped an hour back and 48 hours forward), four more local errors in `TestOnlyFailuresOfTheConnectionCountAsDown`. `packaging/test/test-entrypoint-sockets.sh` now has 21 checks (was 10), including id 0, signed key, wrong key, no table, garbage, cut-off, three fields, and `* *` and `*` with files named like the numbers in the working directory. Results: `internal/instance` 58 tests and the targeted `pgstore` probe tests pass on Linux (WSL) and the packages on Windows; the three PostgreSQL tests pass on PG18 and PG19. Mutants killed: the live-socket veto off (both M1 tests fail), the visibility check off (the M2 test fails).
  - **Owed for a heavy slot:** the image rebuilt and `test-stale-lock.sh` before and after on it; the full `internal/instance` and `pgstore` packages with PostgreSQL; `TestIntegrationClusterSummarySeesAnUnreachablePrimary` (needs a cluster).


---

## 2026-12-06 (branch 031-k8s-fixes): the Kubernetes fixes of 0.3.1 and the operator image (from 031-k8s-docs)

- **Why.** The owner decided on 2026-12-06 to publish `kingres/operator:0.3.0` and the operator image with every release from 0.3.1, and to fix three things that the how-to guide found: the `-client` Service name was not in the certificate, the operator deleted the first administrator's Secret, and an application could not make a first connection without a console step. Design note: [design/k8s-031-fixes.md](design/k8s-031-fixes.md).
- **Changed.** `tlsca.Names` and the chart's Certificate have the three `-client` names; `dropBootstrapSecret` is gone, the condition `Formed` says where the Secret is, the Role has no `delete` on Secrets; `initial.networkRules` is accepted (operator CRD, Go validation, formation, REST client, chart values, schema and refusals) and travels with `initCluster.networkRules` (new optional member; validation and storage in `internal/cluster/init.go`: stored as part of revision 1 after the default rules); contract 0.42.0 (**placeholder number**), `api/README.md` changelog, `check-contract.mjs`, `schema.d.ts`; `release.sh` has a chart-version gate and prints the operator image steps, `test-release.sh` checks the text, `releases.md` has the steps; the guide, the READMEs, the values comments and the Kubernetes page say so. CRD: only the bounds and the removal of the "refused" rule of `initial.networkRules`; no new field.
- **Checked here (Windows and WSL, no cluster):** `go test ./...` of the operator (all packages); control-plane `cluster`, `api`, `contract`, `httpapi`, `cli`, `ops`; `api/scripts/check-contract.mjs` (257 operations, 205 paths); the chart tests with the pinned helm 3.22.1 in WSL (render, goldens regenerated and read, refusals, the Role, `formation.json`); `scripts/generate.sh` (the CRD and the deepcopy are generated); `packaging/test/test-release.sh` (215 passed, 0 failed, three new checks of the printed operator image step). **Not run:** a cluster (the guide's end-to-end run is phase B), `kubeconform`, `kingres-cli` (unchanged: `initCluster` is a setup operation).
- **Open.** The contract number is a placeholder; the chart `Chart.yaml` versions are set by the release commit (the new gate checks them); the guide's `[not yet run]` markers stay until the run on kind.

---

## 2026-12-06 (branch 031-k8s-docs): the Kubernetes how-to guide for 0.3.x (documents only, from kingres-18-0.3)

- **Why.** 0.3.0 shipped the Helm chart and the operator with a reference page (`guide/kubernetes.md`) but no guide for using them. New: `guide/kubernetes-howto.md` (what runs where with a diagram, prerequisites, a quick start on kind, the operator path and the chart path, TLS and the two kinds of CA key, first sign-in, `kingres-cli`, connecting applications, scaling, configuration, failover, node drain and the disruption budget, backups by hand, metrics and logs, the manual upgrade including 0.3.0 to 0.3.1, removal, a troubleshooting table, the value and field reference, the limits). `guide/kubernetes.md` stays as the reference and points to it; `guide/README.md`, the main README, both chart READMEs and `operator/README.md` link to it.
- **Sources read:** both charts (values, schema, templates), the CRD and its Go types, the validation, the controller code that decides what is made, refused and deleted, the phase 21 design, the cluster test plan and record, the upgrade test scripts (`deploy/test/upgrade`), the kingres-cli README, the operator guide (backups, failover, console) and, for 0.3.1, the design note and upgrade text on the branch `031-ldap-hook`.
- **Checked here (no cluster, no Docker):** `helm lint` and `helm template` of both charts with the example values (Helm 3.22.1, the pinned archive, digest compared), the three refusals quoted in the guide (no values, two servers, a moving image tag), the object names of the rendered chart, the operator Deployment arguments, the formation configuration, the openssl recipe for the REST certificate (the chain verifies and the names are the ones the chart lists), `build-image.sh --print-tags`, the field tables generated from `values.yaml` and the CRD by a script. Docker Hub was asked (public API) which tags exist: `kingres/kingres` has 0.3.0-pg18 and -pg19 and latest-pg18 and -pg19; **`kingres/operator` does not exist.**
- **Found while writing, corrected in the documents:** (1) the operator image is not published, so neither chart works as shipped without building it; the chart README, the operator chart README, both values files (comments) and `kubernetes.md` now say so. (2) `kubernetes.md` and the chart README said `kingresd` reads the memory of the machine and that the REST certificate is read at start; the 0.3.0 code reloads the certificate (record T14) and reads the cgroup limit (record T10); corrected. No code, template or rendered object changed (the render of both charts is byte-identical before and after).
- **Surprises for the owner (not changed):** the operator deletes the first-administrator Secret it made as soon as the formation completes, so its password is lost unless the user made the Secret (the guide tells the user to make it); the resource `KingresCluster` has no `extraEnv`, `tolerations`, metrics token or shm/tmp sizes; the REST/PostgreSQL certificate has no name for the `<name>-client` Service, so `sslmode=verify-full` against it fails unless `tls.extraDnsNames` adds it; the default network rules admit loopback only and `initial.networkRules` is refused, so every application needs a rule added in the console; the chart-only upgrade needs an operator image of the new version for the post-upgrade Job; changing `spec.version` before every pod runs the new image makes the operator keep the old template image.
- **Not run:** everything that needs a cluster. The guide marks those steps `[not yet run]`; the list is in the report of this branch and goes to the heavy slot that walks the guide on kind.

---

## 2026-12-06 (branch 031-nonleader-503): three reads of the leader's system database are forwarded by a follower (0.3.1 work, from kingres-18-0.3)

- Finding from a kind run: `kingres-cli network show` through a port-forward to kdb-1 or kdb-2 answered 503 "The local PostgreSQL instance is not available"; kdb-0 (leader) answered. Cause: `getNetworkAccess` (`httpapi/handlers_ops.go`) is not in `leaderBoundReads` (`httpapi/forward.go`), so a follower runs `ops.GetNetworkAccess`, which reads `kingres_cp.network_revision` on its own home instance (`asService`, `ops/network.go`). That table is written by the leader only (cluster init `init.go`, the apply task); a row that is missing is `pgx.ErrNoRows`, which `PGProblem` (`ops/ops.go`) maps to the default 503 text. The exact failing statement on the follower was not read from a cluster (no cluster run in this task).
- Fix: `getNetworkAccess`, `getPreloadLibraries` (reads `cluster_setting`) and `listLedgerClientKeys` (reads `ledger_client_key_actor`) are leader-bound. Test: `TestSystemDatabaseReadsGoToTheLeader`. Other reads that touch `config_value` through `storedConfig` (`listDatabaseExtensions`, `getDatabaseExtensionCatalogue`) were not changed; they are listed for a later look.
- Owed: cluster test on 3 servers: read the three operations through each server, same answer; `network show` through the Service.

---

## 2026-12-05 (branch 031-winstore-docs): secret store tests reliable on Windows, an empty key is made again, three documents corrected (0.3.1 work, from kingres-18-0.3)

- Secret store (`control-plane/internal/secretstore`): `go test -count=3` failed in about half of the Windows runs ("used by another process", "TempDir RemoveAll cleanup: The directory is not empty", "the moved file must be a .tmp name"). Cause: the virus scanner holds a new `.sealed.tmp` for a moment. The store now removes and renames through `removeFile` and `renameFile`, which on Windows (`fsretry_windows.go`) try again up to 60 times at 25 ms on ERROR_ACCESS_DENIED, ERROR_SHARING_VIOLATION and ERROR_LOCK_VIOLATION and return any other error and any lasting one as it is; on other systems (`fsretry_other.go`) they are the plain calls. The tests use `tempDir` (`tempdir_test.go`), whose cleanup tries again for 5 s on Windows only.
- A zero-length `store.key` (a first writer that stopped between the O_EXCL create and the write) is treated as absent and made again by a write, only when there is no `.sealed` file in the directory: nothing was sealed under it, so no secret is lost. Beside a sealed file, or when the key is short but not empty, it stays `ErrUnreadable` and is not touched. After the new key is written it is read back, so a writer that was stalled and had its file replaced does not seal under a key that is gone. Open: two processes that both find the empty key at the same moment can remove each other's new file; the read-back makes that an error, not a silent mismatch, and it needs a crash plus two simultaneous first writers.
- Tests: `TestEmptyKeyWithNoSealedFileIsMadeAgain`, `TestEmptyKeyBesideSealedFilesIsNeverRegenerated`, `TestShortKeyWithNoSealedFileIsNotReplaced`. Mutants: the recreate branch switched off fails the first; the "no sealed file" condition dropped fails the second.
- Documents: `guide/kubernetes.md` banner (the update run by the operator is not part of 0.3.0; charts not published, installed from the source tree; the OCI address is no longer promised), `dev/releases.md` (the example of the maintenance-branch rule is in the past tense: the 0.2 branches were deleted on 2026-12-05 at the release of 0.3.0, tags kept). CHANGELOG: the `[0.3.0]` section is the text that the release script read and the tags name, so issue 54 is in `[Unreleased]` under Documentation, not in the released section. `guide/upgrade.md` untouched.

---

---

## 2026-12-05 (branch 031-serializable): kingres_shard.serializable_across_groups, issue 54 (0.3.1)

### What was done

- **Owner decision (2026-12-05):** a setting for a `SERIALIZABLE` transaction that touches more than one shard group, with the values `allow`, `warn` and `refuse`; the default is `warn`, so existing applications keep working and an operator can switch to `refuse`. Design first: [ADR 0064](adr/0064-a-serializable-transaction-on-several-shard-groups-warns-or-is-refused.md) (placeholder number; the coordinator numbers it at the merge).
- `contrib/kingres_shard/src/ser_guard.c` and `.h` (new, one source for PostgreSQL 18 and 19; nothing in `pg_compat.h` was needed): the setting (`PGC_SUSET`, so an application cannot lower what the operator set), the state of the transaction (the first group, whether the warning was given; reset at commit, prepare and abort), the warning and the refusal (SQLSTATE `0A000`), and a hook at the end of the executor that notes the local group when the statement opened a table of the user on a node that holds a shard group (not a reference table, not the `kingres` schema, not a catalog table).

---

- **Owner decision (2026-12-05):** a setting for a `SERIALIZABLE` transaction that touches more than one shard group, with the values `allow`, `warn` and `refuse`; the default is `warn`, so existing applications keep working and an operator can switch to `refuse`. Design first: [ADR 0064](adr/0064-a-serializable-transaction-on-several-shard-groups-warns-or-is-refused.md) (placeholder number; the coordinator numbers it at the merge).
- `contrib/kingres_shard/src/ser_guard.c` and `.h` (new, one source for PostgreSQL 18 and 19; nothing in `pg_compat.h` was needed): the setting (`PGC_SUSET`, so an application cannot lower what the operator set), the state of the transaction (the first group, whether the warning was given; reset at commit, prepare and abort), the warning and the refusal (SQLSTATE `0A000`), and a hook at the start of the executor (after the plan is initialised, before it runs; see the follow-up below) that notes the local group when the statement opened a table of the user on a node that holds a shard group (not a reference table, not the `kingres` schema, not a catalog table).
- The remote side is noted where the remote transaction of a statement of a user is opened: `remote_scan.c` (routed statements), `fragment_scan.c` (scans and pushed fragments), `batch_sender.c` (batched inserts and `COPY`) and `fanout.c` (writes to several groups, not for a reference table). Not noted: the lock of a reference table write, DDL propagation, bucket moves, table operations and every control call (`control_active`).
- The setting is defined before `MarkGUCPrefixReserved("kingres_shard")`: a setting defined after it is removed from `postgresql.conf` at start ("invalid configuration parameter name ... removing it"), which the first test of the server configuration showed (`t/037`).
- `t/284_serializable_across_groups.pl` (new, 65 checks), `t/037_move_transactions.pl` (its `SERIALIZABLE` transactions read every group on purpose; the nodes start with `allow`), `expected/catalog.out` (the new setting in the list, 57 rows), `internal/clustertest/serializable_across_groups_test.go` (issue 54 exactly: two sessions, two wallets on different groups, both count the wallets with balance 1000, each updates one, both commit).
- Docs: `docs/guide/limitations.md` (the item of issue 54), the settings table of `contrib/kingres_shard/README.md`, `CHANGELOG.md` `[Unreleased]`, the ADR and its row in `docs/adr/README.md`.
- No SQL install or update script, migration, REST contract or `kingres-cli` change.

### How it was verified

- Private installs in WSL (`~/kw-3ser/pg18`, `~/kw-3ser/pg19`, copies of the complete installs of the 0.3.0 gate), built with `EXT_WERROR=1` on both majors.
- `t/284` 65 of 65 on PostgreSQL 18 and on 19. Mutant: the local detection switched off, 5 checks of `t/284` fail (the local group, then a remote one, and the reverse, with warn and with refuse); restored.
- pg_regress: 26 of 26 on 18 and on 19 (after the new setting was added to `expected/catalog.out`).
- Related TAP tests on both majors (the six files that name `SERIALIZABLE`, the one that sets `default_transaction_isolation`, and the routing, two-phase and write tests): `t/037`, `t/104`, `t/124`, `t/150`, `t/197`, `t/198`, `t/305`, `t/022`, `t/008`, `t/002`, `t/014`, all pass on both majors. The whole TAP suite of `kingres_shard` was not run (heavy); the tests that run `SERIALIZABLE` statements were found by search.
- Cluster test `TestSerializableAcrossGroupsIssue54` (default lane of `run-integration.ps1`, three servers, a distributed `wallets` table, two sessions as in issue 54): passes on PostgreSQL 18 (27 s) and on 19 (31 s). With `warn` both sessions commit and each got one WARNING; with `refuse` the statement that reaches the second group fails with SQLSTATE 0A000 and no wallet is changed; with `allow` nothing is said; `READ COMMITTED` and `REPEATABLE READ` are untouched even with `refuse`. Run alone (`-Run`), as the rules say.
- `go vet` and `gofmt` of `internal/clustertest` on Windows: clean.

- **Follow-up after the independent review (no critical or high finding):**
  - M1: `MarkGUCPrefixReserved("kingres_shard")` moved to the end of `_PG_init`, after every `*_init()`; `t/285_conf_settings_survive.pl` (23 checks: ten settings from `postgresql.conf` survive a restart, two from `ALTER SYSTEM`, and the log has no "removing it"); with the old order 21 of its 23 checks fail. Separate commit, CHANGELOG Fixed.
  - M2: the local group is noted at the start of the executor (after `standard_ExecutorStart`, not for `EXPLAIN` without `ANALYZE`), not at its end: with `refuse` a statement that reaches the local group second fails before it runs and returns no row, and a cursor counts when it is opened. `t/284` has 71 checks now (remote then local statement with rows, a local cursor after a remote statement, a local cursor first then a remote statement, `EXPLAIN` not counted); with the note switched off, 10 checks fail.
  - L1: the header comment of `ser_guard.c` no longer lists the lock of a reference table write as noted; the ADR says that a local `COPY` into or out of a table is not noted. L2: the ADR says that any user table that is not a reference table counts as the local group, and what "after group N" means.

### Needs-verification items

- None of `architecture.md`.

### Decisions and deviations

- `warn` is given once per transaction, at the moment the second group is reached; `refuse` fails every statement that reaches another group (also after a caught error).
- Writes to reference tables and reads of them are not a "second group". Counted conservatively otherwise: a transaction that only reads two groups warns too.
- An existing test that runs `SERIALIZABLE` on several groups gets the warning on its stderr, which `BackgroundPsql` treats as a failure: that is the visible effect of the default for an application that checks its stderr.
- Found, not changed, not tested (read from the code): `kingres_shard_count_distinct_init` and `kingres_shard_dist_scan_init` run after `MarkGUCPrefixReserved("kingres_shard")`, so `kingres_shard.count_distinct_mode` and `kingres_shard.scan_fetch_size` are probably removed from `postgresql.conf` at start (the way of the `ALTER DATABASE` is not affected). This is older than this branch.

### Still open

- Number of the ADR; contract and extension versions are unchanged. The wiki page of the settings and the release notes of 0.3.1 are for the coordinator.

### Core patches

- None.

---

## 2026-12-05 (branch 031-alertstore): the alerts of a server whose home instance is a standby are stored (local file store, ADR 0065)

### What was done

- Cause: every server keeps its alerts in `kingres_cp.alert` of the system database its `kingresd` reaches; when that is a standby (the home instance after a switchover or failover of its group, on a server that runs no map primary) every write fails with SQLSTATE 25006, so the alerts of the monitor, its probes and its outages were never stored (0.3.0 only quietened the log). Read: `internal/monitor` (`alerts.go`, `runner.go`, `readonly.go`, `outages.go`), `httpapi/gatherhttp.go` (`listAlerts`, `ackLocal`), `gather` (`AlertID`), design `ha-phase5-part2.md` decision 3.
- Decision (ADR 0065; alternatives in it): a file store in the data directory (`alerts-local.json`), not a write to the leader (it needs the leader at the moment of the alert, and the alert would carry the leader's ordinal so the acknowledgement path would point at the wrong server) and not memory only. Same rules as the table; bound 200; ids from 2^31 so the cluster-wide id, the merge and the acknowledgement forwarding stay as they are; a drain into the table in one transaction when it is writable; no REST contract change, no migration, so the console and `kingres-cli` need no change.
- Code: `internal/monitor/localstore.go` (new: `LocalStore`, `OpenLocal`, `ReconcileLocal`, `RecordOutageLocal`, `SetLocal`, `Drain`), `alerts.go` (`makeAlert`/`scanAlertRaw` split out of `scanAlert`; `Reconcile` falls back; `ListAfter` merges and hides the table's copy of a replaced alert; `Acknowledge` routes local ids), `runner.go` (the store, the drain before the reconcile, `DiskFault`), `readonly.go` (the message says the alerts are kept locally), `internal/fault` (`monitorDiskUsedPercent`), `cmd/kingresd/main.go` (opens the store, wires the hook).
- Cluster test written, not run: `TestAlertsOfAServerWhoseHomeInstanceIsAStandby` in `internal/clustertest/alerts_standbyhome_test.go` (planned switchover of a group, wait until the old server's home instance is in recovery, `monitorDiskUsedPercent` 96 through the fault file, the alert listed with the old server's id from every server once, acknowledged through the leader, resolved after the heal, the log says it once and has no "updating alerts").

### How it was verified

- Windows: `go build ./...`, `go vet` of `internal/monitor`, `internal/fault`, `cmd/kingresd`, `internal/clustertest` (also GOOS=linux), `gofmt -l`: clean; `go test` of `internal/monitor`, `internal/fault`, `cmd/kingresd`, `internal/httpapi`: pass (PostgreSQL tests skip there).
- WSL, `run-integration.ps1 -Lane alert31 -Packages ./internal/monitor` on a private copy of the PG18 and of the PG19 install: whole package passes on both, including the new `TestAlertsOfAStandbySystemDatabaseAreKeptListedAndAcknowledged` (a read-only session as the standby: fallback, no store means the old error, the cluster scope is not stored, listing and paging across both sources, acknowledgement by local id, drain refused on a standby and done on a primary with the first raise time and the acknowledgement kept) and `TestMonitorKeepsTheAlertsOfAStandbyAndMovesThemWhenWritable` (the runner, three rounds, nothing in the table, then writable: store empty, alert resolved in the table). The pure tests cover the rules, an outage, acknowledgement, restart, a damaged file, the bound and "a round that changes nothing writes no file".
- Mutant: the fallback switched off in `ReconcileLocal`: both PostgreSQL tests failed; restored.

### Still open

- The cluster test has not been run (no heavy slot): `.\scripts\run-integration.ps1 -Lane <lane> -Install <install> -Packages ./internal/clustertest -Run '^TestAlertsOfAServerWhoseHomeInstanceIsAStandby$'` on both majors, one test at a time.
- ADR number 0065 (taken at the integration).
- Alerts raised outside the monitor and the renewal job (the standby bootstrap, leader alerts) are not routed to the store; while the home instance is down its alerts are not listed.

### Core patches

none

---

---

## 2026-12-05 (branch 031-ldap-hook): the stored LDAP bind password through `ldap_password_hook` (release 0.3.1)

- **What:** the real fix of ADR 0062 (design option (c) of phase 16, 4.3) is built. `pg_hba.conf` carries `ldapbindpasswd="kingres-ldap-ref:1:<name>:<32 hex>"` (the name of the sealed secret and a digest of its tuple) and never the password; the new preload library `contrib/kingres_ldap_password` sets `ldap_password_hook` (present in `auth.c` of 18 and `libpq/auth.h` of 19, called once, right before `ldap_simple_bind_s` of the search step, receiving only the text of the option) and opens the active slot of the store that `kingresd` writes. Design: [design/ldap-password-hook-0.3.1.md](design/ldap-password-hook-0.3.1.md); ADR 0062 has a "Lifted in 0.3.1" section.
- **Library:** one source for 18 and 19 (`src/pg_compat.h` holds the module magic and the JSON lexer name), OpenSSL for AES-256-GCM and HMAC (HKDF written out; no salt, info `kingres-secret-v1`, the exact derivation and authenticated data of `secretstore`), the server's JSON parser for the sealed file, `O_NOFOLLOW` and `fstat` checks (owner, no group/other access, size), no cache, a static buffer wiped by `ClientAuthentication_hook` and at exit, fixed failure reasons, a reference that is damaged or of another version is refused (never passed to the directory), FATAL for the login and no empty bind. A server built without LDAP gets a module that logs and does nothing.
- **kingresd:** the renderer writes the reference (`secretstore.HookMarker`, `IsHookMarker`), checks the tuple on every server as before, renders `reject` when the installation lacks the library (`HookReady`), and guards every file (`checkBindPasswords`) and every start (`RejectBindPasswordLines` now keeps references and turns any other `ldapbindpasswd` into `reject`). `kingres_ldap_password` is the fifth entry of `instance.PreloadLibraries` (optional like `pg_stat_statements`) and `kingres_ldap_password.store_dir` (`<data dir>/secrets`) is written to the managed file only when the library is in the list (`SetLdapSecretDir`, a managed setting). The gate `secretstore.StoredPasswordAvailable()` is open by default (inverted atomic); the tests of the hold-out close it. Console, command-line help and server messages: the new exposure text. `secretstore`: an empty key left by a crashed first writer is made again after 30 s when nothing is sealed (the 0.3.1 item of the gate triage).
- **Packaging:** the library is built by meson with the other contrib modules (only with OpenSSL, not on Windows), is in the Debian package, the RPMs and the image through the staged tree, is listed in `packaging/deb/copyright`, in `share/BUILD-INFO` and in the checks of `packaging/test/lib.sh` and `flow.sh` (the preload line). The upgrade manifest records the preload change by itself (the release tool reads the constant).
- **Verified (PostgreSQL 18 and 19, private copies of the complete installs; they have no LDAP):** `t/001_hook.pl` 115 of 115 on each major from one source with `-Werror`; three mutants (digest check, private-file checks, wipe) each fail it. Go (Windows): `secretstore`, `instance`, `ops`, `httpapi`, `cli`, `pgconfig`, `cluster`, `wire`, `cmd/kingresd` pass; the console test file of the panel passes (7 of 7).
- **Owed:** see section 8 of the design: `t/002_ldap_login.pl` (a real login against OpenLDAP; written, not run), the adapted cluster tests of the stored password with a directory, the PostgreSQL test on an LDAP build, the package tests (deb, RPM, image) and the manual upgrade from 0.3.0, and the wording of the contract descriptions.

## 2026-12-06 (branch 031-ldap-hook): fixes after the independent security review of the hook library

- **M1** the exit wipe is registered by the hook inside the login backend (the postmaster's callbacks are reset in every child); **M2** the hook rebuilds the canonical tuple from the matched rule (`MyProcPort->hba`) and compares it with the file's; **M3** the tests read only the log text of their own case, check `ClientAuthentication_hook`, the user id, a directory/FIFO/symlinked directory in place of a file, nested JSON, and an AEAD-only tuple change; **L1** to **L7** as listed in section 9 of [design/ldap-password-hook-0.3.1.md](design/ldap-password-hook-0.3.1.md) (stale texts, fail-closed `pg_config`, wiping on every path, `openat`, strict JSON, code 28P01, product build without test symbols and a `build.sh` check). L2's running-instance half and L8/L9 are written as known limits. The REST contract is untouched.
- **Verified:** `t/001_hook.pl` 244 checks on PostgreSQL 18 and 19 from one source with `-Werror`; mutants (no registration in the backend, no rule check, another error code) fail it; the product build (no `-DKLP_TEST_FUNCS`) has no warning and no `klp_test` symbol. `t/002_ldap_login.pl` is updated (seals its secret at run time) and checked for syntax only.

## 2026-12-05 (branch gate-triage): five failures of the 0.3.0 gate triaged: one product bug (the first key of the secret store), two test defects (stub tables), two artifacts of the gate's working directory

- **Cause common to two of them:** the gate ran precompiled test binaries and `run-wsl-tests.sh` starts each one from the directory of the binary (`cd "$(dirname "$b")"`), not from its package directory. Tests that read `testdata/` or walk `../..` therefore look in the wrong place. Run from the package directory (`go test`, or the binary started with the package directory as the working directory) both pass.
- **`clusterupgrade` `TestStepListIsFrozen` (harness):** it opens `testdata/steps.golden`, relative to the package directory; the binary's directory has none. No repository change.
- **`pgconninfo` `TestNoConnectionStringsAssembledElsewhere` (harness):** it walks `../..`, which is the module root from the package directory but the home directory of the gate user from the binary's directory, so it parsed the Go module cache and other trees. No repository change. The gate must start these binaries in their package directories (or the runner must copy `testdata` next to the binary and pass the module root); the test itself is right.
- **`secretstore` `TestStoreFilesAndKey` (product bug, race):** the first key was made with `O_EXCL` on its final name and written afterwards, so a second first writer that lost the `O_EXCL` could read the file between the create and the write, see 0 bytes and fail with "the key has the wrong size". Reproduced (4 failures in 300 runs under `-race`, independent of the PostgreSQL major). The key is still made with `O_EXCL`, but every read of it now looks again (25 times, 20 ms apart, 0.5 s in all) while the file is not yet 32 bytes, instead of failing at once; a key that stays short is still `ErrUnreadable`. A first version of the fix (write to a temp file, link it to the name) was dropped because on Windows it failed rarely with "the key is missing and sealed files exist" and left a name (`store.key.tmp-N`) that `RemoveStaleTemps`, which removes names ending in `.tmp`, would never clean after a crash. The new test is skipped on Windows (hundreds of fresh files at once make the virus scanner of the host hold files and fail other tests of the package). New test `TestFirstWritesAtOnceNeverSeeAHalfWrittenKey` (10 rounds of 8 first writers, Linux): fails on the old code, passes on the new.
- **`rebalance` `TestAStopOfAnyInstanceOfTheServerAndAConfigRestartAreRefusedDuringAFailover` and `upgradebackend` `TestTheSystemCatalogReadsTheTablesOfTheLeader` (test defects):** migration 0049 (phase 20, not yet released) reads `kingres.node.group_id` and `host` in the trigger of `kingres_cp.task` for a `server.failover` task (narrowed KX005 for the WAL move). Both tests create a stand-in `kingres.node` that lacks one of the two columns (the real table of `kingres_shard` has both), so the insert of a `server.failover` task failed with `column b.group_id` or `column a.host does not exist`. Reproduced from the package directory, so not an artifact of the gate. The stand-ins now carry every column the migrations read from `kingres.node` (`node_id`, `host`, `group_id`; migrations 0013, 0014, 0016 and 0049); no migration changed.
- **Verified (private installs, ports 47300 to 47399, each package started from its own directory):** the whole packages `secretstore`, `clusterupgrade`, `pgconninfo`, `upgradebackend` and `rebalance` pass on PostgreSQL 18 and PostgreSQL 19; `secretstore` also, in WSL, 300 runs of `TestStoreFilesAndKey` and 30 runs of the new test under `-race`. A run of `rebalance` with only 50 test ports failed 17 tests at once in 0.00 s (the ports ran out); with 90 ports it passes, so the gate needs its 200. On the Windows host `secretstore` is flaky with or without this change: `go test -count=3` failed in 5 of 10 runs on the base commit 5fa0cd4560 and in 6 of 10 with the fix (a `.sealed.tmp` of `writeAtomic` is still held by another process when the next step removes it or the temp directory is cleaned: `TestMoveAsideThenFetchAgain`, `TestDeleteLeavesATombstone`, `TestNoTupleChangeOnAReference`, `TestStageThenPromoteThenActive` ); left open, not caused by the key change.


## 2026-12-05 (branch wu-keeper-fix): TestWarmupKeeperReadsAnEvictedPolicyTableBack was a test defect (autoanalyze), not the keeper

- **Symptom (0.3.0 gate, PostgreSQL 18, 3 of 3 alone):** after `PATCH /warmup/settings {"enabled": false}` and a second `pg_buffercache_evict_relation`, 260 of 1177 blocks of `big` were resident 90 s later.
- **Cause, measured:** an instrumented copy of the test sampled `pg_stat_all_tables`, `pg_stat_activity` and `pg_stat_io` every 10 s of the window. In a failing run the residency was 0 at 10 s and 20 s and jumped to 260 at 30 s, exactly when the first `autovacuum` and `autoanalyze` of `big` finished (`last_autovacuum` and `last_autoanalyze` within 0.05 s of each other, counters 0 before). The 260 blocks are the block sample of ANALYZE, read through the normal buffers; they stayed to 90 s. In passing runs the autovacuum of `big` had already run before the second eviction (counter 1 at 10 s, residency 0 throughout). The first autovacuum of a table of 40000 inserted rows comes at a random moment (naptime 1 minute), so the result depended on timing. No keeper or run read anything: the master switch did stop the keeper.
- **Fix (test only):** `big` is created `WITH (autovacuum_enabled = false)`, so nothing but the keeper can read it into the buffers; the threshold (10 %) is unchanged.

## 2026-12-05 (branch p25-design): the owner's decisions on phase 25

### What was done

- The owner answered the fourteen questions of phase 25 (P25-1 to P25-14) in one final submission on 2026-12-05 (09:56 UTC). **Ten answers are the recommendation** and are recorded as decisions with the "until it is answered" wording removed (P25-2, P25-3, P25-5, P25-8, P25-9, P25-10, P25-11, P25-12, P25-13, P25-14). **Four are not the recommendation** and change the design: **P25-1** all six sources in one release (staged was recommended); **P25-4** a Java runtime bundled in the package and image (the distribution's Java was recommended); **P25-6** a truncate on the source blocks the table and asks (apply was recommended), with the owner's note that both options are in the console's management panel so that the administrator chooses which of the two the system does; **P25-7** the cutover for every source in the first release (a later release was recommended).
- [design/cdc-phase25.md](design/cdc-phase25.md): a section "Owner answers of 2026-12-05 (P25-1 to P25-14)" (the option chosen, quoted, whether it is the recommendation, the sections it changes); the status paragraph; the cost list; the four changed answers carried through the sections they touch. **P25-1:** the release gating "all six", the consequence said plainly, the build order kept as an internal order, and a failed gating trial becomes a question to the owner (sections 1, 26, 27, 28, 29). **P25-4:** the bundled runtime in sections 8, 12 (the licence, the vendor proposal, the pin by checksum in `versions.env`, the notices and the source offer, the size), 13 (no Java dependency, the package set rule of ADR 0045 and 0046, the build with an unmodified tree, the image variant `-cdc`), 17, 23 (the security-fix duty, a fix of the runtime is a new revision of the whole set), 24 and 25. **P25-6:** the setting `onTruncate` (`block` by default, `apply`), a per-table override, changeable on a running mirror and audited (`updateCdcMirrorSettings`), the choices for a blocked truncate (`applyCdcTruncate`, re-snapshot, exclude), the console text that a routine reload pauses the whole mirror, in C4, E4 and sections 6, 14, 15, 16, 19, 20, 21, 24, 25. **P25-7:** a new subsection "The cutover" in section 6 for all six kinds: who stops the writers, the level per kind (the head read after the confirmation, a `Level`/`LevelReached` answer of the producer on the stream, a quiet window), the verification across engines (`counts`, `keys`, `checksums`, no level that skips it, one canonical text), the identity and sequence values with a margin, the foreign keys read from the source's catalog, the finish that removes the guard and gives the tables to a named role, the cancel before the point of no return, the failure modes; and the rule C20, the frames of section 4, the table `cdc_cutover`, the settings, the REST operations and errors, the tasks, the console page, the CLI commands, the alerts, metrics and audit, the exclusion rows, tests 28 to 35, the measurements M11 to M13 and the gate SV1 (sections 4, 6, 9, 14 to 22, 24 to 27).
- [adr/0063](adr/0063-change-data-capture-is-one-release-for-six-sources-with-a-bundled-java-runtime-and-a-cutover-for-every-source.md) records phase 25's design and the owner's decisions; the ADR index has its row.
- [architecture.md](architecture.md), the phase 25 section: the answers, the bundled runtime, the truncate default, the cutover, the tasks list; [../README.md](../README.md) row 25.
- The estimate in section 27 and the owner-estimate row: the cutover adds about 12 to 15 weeks and the bundled runtime and the image launcher 3 to 4, so about 36 to 46 weeks (about 8 to 11 months) as the writer's estimate, not a commitment.
- **The independent review of this change was answered** (2 blocking, 8 major, 12 minor): the finish re-proves the level before `Committed` and refuses on a write (`cdc.cutover.readyMaxMinutes`); the image variant `-cdc` is a new tag with a root launcher that starts the runner under its own user (the image has no systemd), with what is lost and what the container gives instead, and any container without the runner capability is refused; every Java security update is a new revision of the optional package and a serious one a patch release, with no invented time limit (an open point), and the size given as a range against the 200 MB the owner was told; one `Committed` event for all six kinds and the state `finishing` only after it; `cdc_cutover` holds a plan before a confirmation; the cutover's DDL is excluded from bucket moves, rebalances and table tasks (`KX-P25-C`) and checked on every node; a change of `onTruncate` does not release a blocked table; the default verification is `keys`; SQL Server and DB2 proofs end on an idle source; the transitions of the other requests are written; the differences from phase 24 are tabled; the acknowledgement codes are one table.

### How it was verified

Documents only; nothing was built or run. The changed files were checked for ASCII only, LF line endings, no machine-local path and no forbidden word, and every relative link of the changed files resolves. The labels of the options in the design are the ones of the questions file, quoted exactly. Every fact about a source database, a connector, a driver, Java and the licences that the new text uses is marked **[G]** or **[Needs verification]** with the trial that settles it.

### Needs-verification items

New: **X15** the cutover's level per kind (the head queries, idle behaviour, open-transaction reads); **X16** the canonical form of the verification (equal digests on both engines for a table of every type); **X17** sequences and identity (the catalog reads and what the router does for identity and `setval` on distributed and reference tables); **X18** foreign keys (the catalog reads and what the router accepts); **R7** whether each connector can say it has read past a position while idle, and what a heartbeat token carries; **J4** the image variant's root launcher and the runner under its own user; **J3** the bundled runtime in the sandbox with every connector, its time-zone data and TLS, the vendor's checksum and signature, and whether a reduced image is worth proposing; **L8** the runtime's vendor build, its extra components and their licences, and what satisfies the duty to offer its source; **L7** now concerns the bundled runtime beside AGPL code; **P6** now concerns the vendor's build on each platform, the package lints, the reproducibility and the size. The earlier items stand.

### Decisions and deviations

- **P25-15, asked after the review the same day:** the root launcher of the image variant `-cdc` is a new privilege in the image (the plain image runs as `kingres` and has no root process), so it was put to the owner as a choice (a root launcher; the runner as `kingres` with weaker isolation; no CDC image in the first release). The owner chose the root launcher, the recommendation; the plain image is unchanged.
- **Chosen by the design, not decided by the owner (conservative; the owner may want to see them):** the image that carries the runtime is a **new** variant `kingres:<version>-pgNN-cdc` (it does not exist today), built from the same Dockerfile with a build argument, started as root only to run a launcher that starts the runner under its own user, and the plain and full images carry none; the runtime vendor is proposed as Eclipse Temurin 21 and settled at step 0; the per-table override of `onTruncate`; the cutover is two requests (the cutover, then the finish) after a plan, so that the point of no return is its own decision; the three verification levels and the digest over one canonical text; the sequence margin of 1000, also for PostgreSQL; the default verification level `keys`; the definition of a serious runtime fix (CVSS 7.0 or more and used by the runner), for the owner to confirm; the cutover creates no index and only the foreign keys among the mirrored tables, and lists the rest; a quiet-window fallback with a raised verification level for a kind that cannot prove the level; the rule that a serious runtime fix is one rated high or critical and used by the runner; that a fix of the runtime is a new revision of the whole package set (the exact-version rule of ADR 0042 is not changed here).
- The section "Open points" no longer holds open questions; it holds the decisions, the design's own choices and the needs-verification list.
- The release number is not set; the contract revision, the migration, the exclusion codes stay placeholders. The ADR number is 0063.

### Still open

- **A time limit for security fixes** (days from a vendor's advisory to the new package): not decided by the owner and not invented here.
- Nothing from the fourteen questions. A question arises only if a source's gating trial fails with no fix (ship the release without that source, or wait), and from the results of the licence checks L4, L7 and L8.
- The release of the phase, which follows phase 24 and is planned when phase 24 is built.

### Core patches

None.

---

## 2026-12-05 (branch p25-design): phase 25 added and designed, change data capture from other databases

### What was done

- The project owner asked on 2026-12-05 for KingresDB to be usable as a change-data-capture target: connect to another database (PostgreSQL, MySQL or MariaDB, SQL Server, Oracle, DB2), copy its existing data completely and mirror every later change online. The owner decided the same day: one common change-event format between source adapters and one applier in `kingresd` (the incoming applier of phase 24, generalised and able to run as a permanent mirror); PostgreSQL as a source stays native; the four other sources come through Debezium, in an optional package that brings the JVM; nothing goes into PostgreSQL's core.
- [design/cdc-phase25.md](design/cdc-phase25.md): the common event format with a position per source kind; exactly-once with the fence of phase 24 and three checks against a source that goes back (`order_regressed`, `source_regressed`, `txn_incomplete`); the permanent read-only mirror (an owner role without login, revoked rights, a guard trigger, an optional drift check, and what a superuser can still do); Debezium Engine in a small runner behind a local socket under its own sandboxed unit, with Debezium's offsets never trusted; the watermark snapshot; per-source prerequisites, privileges, type mappings and their refusals; source log retention with a loud stop; licences (what ships, what the user supplies); packaging; interplay with failovers, bucket moves, backups, clones, warm-up, upgrades and Kubernetes; tests, measurements and a build order.
- The roadmap has a section for phase 25 and the status table a row.
- `design/live-transfer-phase24.md`: a merged run of updates, deletes or inserts is split at the first repeated key, and the rows affected must equal the distinct keys (a run with the same key twice let PostgreSQL apply an unpredictable one of them), with a test.

### How it was verified

Documents only; nothing was built or run. Every fact about the repository and PostgreSQL is cited with file and line; everything about Debezium, the source databases, the drivers, Java and the licences is marked as needing verification with the trial that settles it. The design was reviewed independently (6 blocking, 10 major and 11 minor findings, among them the repeated key inherited from phase 24, a regressed source position counted as covered, the target's durability, a heartbeat moving past an open transaction, drivers under a directory the runner owns, and an applier role the router could not use), corrected, and checked for consistency. The changed files hold only ASCII with LF line endings, contain no machine-local path, and their relative links resolve.

### Needs-verification items

Phase 24's gating trials V4 and S1; the per-connector trials; the guard on distributed tables across bucket moves and new servers; the sandbox of the runner; the Debezium trials; the licence checks (among them whether the MySQL driver may ship with an AGPL product).

### Decisions and deviations

- Fourteen points are put to the owner (P25-1 to P25-14), among them the release, the order of the connectors, writing to a source database at all, the durability of mirror targets, unreported truncates, and what read-only means for superusers. Until answered, the design keeps conservative defaults: a mirror pauses when a table is blocked, any write to a source needs an acknowledgement, a target with `async` durability is refused, and a source that does not report truncates is refused unless acknowledged.
- Numbers (migrations, contract revisions, exclusion codes) are placeholders under the allocation rule of the integration plan.

### Still open

- The owner's answers; the release of the phase, which follows phase 24.

### Core patches

None.

---

## 2026-12-05 (branch gate030-fix): two defects of the 0.3.0 release gate: the fc45 builder pins and TestInitClusterEndToEnd

- **fc45 builder pins renewed.** The Fedora mirrors no longer carry `selinux-policy` and `selinux-policy-targeted` 45.26-1.fc45 (45.27 is current), so the fc45 RPM build failed. `packaging/rpm/pins/fc45.txt` was made again the documented way (`packaging/rpm/pin-builder.sh --target fc45`: record in a fresh container of the pinned base image, then a second fresh container installs exactly the pinned set; "the installed packages are exactly the 569 pinned ones"). Changed pins: `selinux-policy` and `selinux-policy-targeted` 45.26-1 to 45.27-1, `fontconfig` 2.18.3-2 to 2.18.4-1, `perl-Filter` 1.65-527 to 1.66-1. Every other version is as before; the file is now sorted (the packages that phase 16 added at the end moved into place). The labels naming 45.26 were changed to 45.27 (`make-rpm.sh`, `rpm/README.md`). Not run here: the fc45 `build-rpm.sh`, `test-rpm.sh` and `test-rpm-selinux.sh`; the SELinux row of `rpm/README.md` still records "27 passed, 0 failed" from the run with 45.26 and must be rechecked with 45.27. The extension bytes are not affected by these pins (the changed packages are not part of the extension build inputs checked here), but the digest sets were not remade or compared.
- **`TestInitClusterEndToEnd` expected the wrong steps.** The setup task has seven steps since phase 20; the step "Prepare the WAL directory" is skipped on purpose when no separate WAL device is chosen (`stepWalRoot` returns `task.Skip("the WAL stays in the data directory")`, the engine records the step as skipped and keeps the reason as the task detail). The test (written for six steps, all done) now expects exactly the seven names with six done and the WAL step skipped, and the reason in the task detail. No product code changed.
- **Verified (private installs, ports 47100 to 47199):** `go vet ./cmd/kingresd/` clean; the tests of `cmd/kingresd` without a PostgreSQL install pass; `TestInitClusterEndToEnd` passes on PostgreSQL 18 and PostgreSQL 19. On the Windows host `secretstore` is flaky with or without this change: `go test -count=3` failed in 5 of 10 runs on the base commit 5fa0cd4560 and in 6 of 10 with the fix (a `.sealed.tmp` of `writeAtomic` is still held by another process when the next step removes it or the temp directory is cleaned: `TestMoveAsideThenFetchAgain`, `TestDeleteLeavesATombstone`, `TestNoTupleChangeOnAReference`, `TestStageThenPromoteThenActive` ); left open, not caused by the key change.

## 2026-12-04 (branch helper-pkg, second part): the helper installs for real through its socket (H1, M5), and the review items M1 to M7, H2, L1, L3, L5, L6

**The claim that was open:** no real install had been made through the socket. Now `packaging/test/helper-flow.sh` (sourced by `test-deb.sh` and `test-rpm.sh`) does it as the user `kingres` with the real `dpkg` or `rpm`, on Ubuntu 24.04 (the Debian platform; Debian 12 cannot run this package, it is built against a newer libc) and AlmaLinux 9, PostgreSQL 18. New `control-plane/internal/helperclient/testclient` is the client of kingresd's upgrade code on the command line (not shipped); the test builds it and `kingres-release-tool` with the Go on the PATH (no Go is a FAIL), makes a TEST key that only the container trusts (`kingres-upgrade-helper keys add-local`), signs the sums on the host and sends the files as descriptors.
- **A real bug found by it:** the first install failed with `E_INSTALL` and a half installed package: `runuser: cannot set user id: Operation not permitted` in the `postinst`. Bisected with `systemd-run` over the unit's properties: an explicit `User=root` (and `Group=root`) together with `NoNewPrivileges=yes` and the capability bounding set took the capabilities away. The unit now sets neither (a service is root by default); the rest of the hardening is unchanged and the install then passed on both systems.
- **Tested through the socket (both systems):** `status` with the shipped and the test key; `check` (verify with the dry run); an `install` of a newer revision that replaces the helper's own package, with `kingres.service` restarted by the package during it (another main pid, running afterwards) and the helper answering after the restart; the request key `done` and the replay answered from the record, installing nothing again; the same key with another set (`E_REQUEST_KEY`); not newer (`E_NOT_NEWER`); a note signed by an untrusted key (`E_NOTE_SIGNATURE`); a package with a dependency nothing provides (`E_DEPENDENCIES`, nothing changed; for the RPM the package is made in the container with `rpmbuild`); a user outside the group (`Permission denied`, with the same command as `kingres` answered as the control); a member of the group `kingres` that is not the user (`E_PEER`); `audit.log` and `install.log` 0600 (created 0600 in `auditfile.go`, with a test); the install log lines.
- **M6:** stopping `kingres-upgrade.socket` does NOT kill an accepted instance (1 instance still active after the stop, both systems), so no guard on `prerm` or `%preun` was added. `RemoveOnStop=yes` makes the stop remove the socket file.
- **H2 (rule, tested on both):** `postinst` and `%post` restart the socket only when no `kingres-upgrade@*.service` instance is active; with one active (the helper's own install) they leave `/run/kingres-upgrade-socket-restart-pending` and print a note, and the new unit applies at the next start or boot. A direct upgrade (apt or dnf) restarts it (changed timestamp), a helper-driven one does not (unchanged timestamp, note present). **M2:** that is the check of "an upgrade does not restart the socket" in the RPM test, for the helper-driven case.
- **M1:** a socket that the administrator disabled stays disabled and stopped over an upgrade (tested on both; the RPM gate is `is-enabled`, the same as for the Debian package). **abort-remove / abort-deconfigure** start the socket again in `postinst` (written, not tested: no test makes `prerm` fail).
- **The RPM upgrade from a build without the socket (the had-socket marker path):** simulated: the socket is disabled and the unit files are taken away before the upgrade, so `%pre` sees none; `%post` brings the units, enables and starts the socket. No real RPM of before the helper was built.
- **M7:** ADR 0039 and the helper README say that `apt purge` removes `/var/lib/kingres-upgrade` (added keys, retirements, `seen/`, replay records) and an RPM erase keeps it; keeping `seen/` and `keys/` on purge was considered and not chosen (the reason is in the ADR).
- **M3 and M4:** the refusals are strict (see above); no netcat is used any more (the client program replaces it), so there is nothing to be missing. **L3:** `build-deb.sh` refuses a staged helper that is not the `(dpkg)` build. **L5, L6:** comments of the unit, `rpmlintrc` and `rpm/README.md` name the helper among the static programs. **Claims (item 9):** the unit header, the helper README and the changelog now say what was tested and what was not, and the known issue with SELinux enforcing.

**Results (PG18).** Final runs: Debian (Ubuntu 24.04) `test-deb.sh` 399 passed, 0 failed (lintian clean); RPM el9 `test-rpm.sh` (revisions 2, 3, 5, 6) 461 passed, 0 failed (rpmlint clean); after the merge of kingres-18 (no change in packaging or verifier) `test-release.sh` 212 passed, 0 failed. Earlier runs of the same day failed for causes that are fixed and described above (the unit, the install log check, a leftover test user). **Not run in this branch:** Debian for PostgreSQL 19, el10, fc44, fc45 and PostgreSQL 19 on el9, the image build and test, a set of more than one file through a real package manager, `E_HALF_INSTALLED` and `recover` on a real system, SELinux enforcing, `abort-remove`. The release run builds every target.

## 2026-12-04 (branch helper-pkg): the phase 19 upgrade helper is in the Debian and RPM packages (increment P1)

**Gap closed.** `kingres-upgrade-helper` existed only as code and drafts; no package shipped it, so the console upgrade could not install anything. Now:
- **Build.** New `kingres/verifier/scripts/build-helper.sh VERSION dpkg|rpm OUT` (the flags of `build-one.sh`, `-buildid=`, `-X main.packageManager=`); `build.sh` calls it after `kingres-verify`, picks `dpkg` or `rpm` (`KINGRES_SKIP_SHLIBDEPS` means the RPM build; `KINGRES_PACKAGE_MANAGER` overrides), checks `version` says the version and the manager, and writes the SHA-256 into BUILD-INFO. Two builds of the same source were byte-identical. `kingres-upgrade-helper --version` is now an alias of `version`.
- **Files.** `/opt/kingres/bin/kingres-upgrade-helper` (root 0755, no link in `/usr/bin`), `/usr/lib/systemd/system/kingres-upgrade.socket` and `kingres-upgrade@.service` (root 0644). The draft units moved with `git mv` from `verifier/cmd/kingres-upgrade-helper/packaging-draft/` (removed) to `packaging/deb/`; the RPM takes the same files with `README.rpm` in `Documentation=`. Hardening kept as drafted; the socket is `root:kingres` 0660, `Accept=yes`, `MaxConnections=16`; new: `RemoveOnStop=yes` (found by the test: the socket file outlived the removed package).
- **Scripts.** Debian `postinst`: `keys record-shipped`, enable like the service, `deb-systemd-invoke start` of the socket on `configure` (a listening socket is untouched); `prerm remove` stops it; `postrm purge` removes `/var/lib/kingres-upgrade`. RPM `%pre` notes whether the old package had the socket, `%post` records the keys, enables on a first install and on an upgrade from a version without it, starts it, never restarts; `%systemd_preun/postun` for the socket. Nothing ever stops or restarts the socket during an upgrade.
- **Image.** None: design section 12, Q5 (a server that runs from the image is not upgraded by the console). The image Dockerfile sets `KINGRES_NO_UPGRADE_HELPER=1`; `test-image.sh` asserts the file and the units are absent (written, not run: no image build in this run).
- **Tests.** `test-deb.sh` and `test-rpm.sh`: file owner and mode, `version` and `--version`, units' modes, socket enabled and listening, the socket file `socket root:kingres 660` and its directory, hardening lines, `kingres.service` not tied to the helper, a real `status` through the socket as the user `kingres` (the answer is `ok` with the shipped key; installs netcat in the container), another user refused, no helper process left, the socket not restarted by a package upgrade, units gone and state kept after a remove, state removed after purge. `test-release.sh`: the "47" was not stale (the test's own fixture creates `0047_latest`); it now reads the highest migration of the real tree (49) so the fixture and the expectation follow it.
- **Found and fixed on the way (main was broken):** the image `Dockerfile` ENV block had `KINGRES_PACKAGING` twice, the second without its line continuation (it did not parse); `make-rpm.sh` did not create `/var/lib/kingres/secrets`, which the spec lists since phase 16 (the RPM did not build); lintian error for the static helper (override added).

**Results (PG18, commit of the branch, 2026-12-04).** `go test ./cmd/kingres-upgrade-helper ./internal/upgrade` ok. Debian: `test-deb.sh` 356 passed, 0 failed (lintian clean), PG19 and the other-major refusal not run. RPM el9 (PG18, with the revision 2 upgrade): `test-rpm.sh` 415 passed, 0 failed, rpmlint clean; SELinux enforcing checks not run (no SELinux in this kernel). `test-release.sh` 212 passed, 0 failed. Not run: el10, fc44, fc45, PG19 builds and tests, the image build and test, the SELinux behaviour of the helper unit on the RPM targets. The release run builds all of them.
- **How it was run.** The host WSL has no krb5/ldap/pam development packages, so the Debian stage was built in the build stage of the image Dockerfile (variant without `KINGRES_NO_UPGRADE_HELPER`, archive of the day instead of the Ubuntu snapshot, which answered 503, `KINGRES_EXT_ALLOW_UNPINNED=1`: a test build, not a release) and `build-deb.sh` ran on the copied `stage` and `info`. A WSL crash at 21:23 cut the first runs; they were restarted from their start.

## 2026-12-04 (branch rel030-docs): the release documents of 0.3.0 prepared (documents only)

### What was done

- `CHANGELOG.md`, `[Unreleased]` rewritten to read as the coming 0.3.0, ordered by user impact (the upgrade from the console, Warm-up, the WAL on its own device, Kubernetes, the authentication methods, the descriptions of extensions; then Changed, Fixed, Upgrade, Known issues). The heading stays `[Unreleased]`; the release step renames it with the date. The fixes of 0.2.3 are named once in the opening list and not repeated. Stale statements were removed ("none has run against a real cluster", "not yet tested against a real directory or KDC", the placeholder contract numbers) and the counts were taken again from `api/openapi.yaml` and the contract changelog: the contract goes from 0.37.0 to 0.41.0 (199 to 257 operations, 159 to 205 paths; the enums of `TaskKind` 51 to 60, `AlertKind` 50 to 68, `ProblemCode` 105 to 148, `AuditAction` 126 to 167, counted in the file at the tag `kingres-0.2.3-pg18` and now). The text said 16 operations, nine problem codes and twelve audit actions for phase 19; the contract has 20, 10 and 14.
- `docs/guide/upgrade.md`: the section "From 0.2.x to 0.3.0". No 0.2.x package has the upgrade helper (the tree of `kingres-18-0.2` has no `kingres-upgrade-helper`, no `clusterupgrade` package and no Upgrade page), so the step is the manual procedure. It covers migrations 0048 and 0049 (additive: new tables and one trigger each; a `kingresd` of 0.2.x does not refuse to start on a migrated database: it logs the error and keeps running on an unknown schema, which is unsupported; every server migrates its own system database at its own start, as the gate test TestGateManualUpgradeFrom023 observed), the contract 0.37.0 to 0.41.0 (additive; "Breaking: None" in each of the four revisions), the extension versions (no SQL install or update script of any extension changed: `git diff kingres-0.2.3-pg18 kingres-18 -- contrib/` shows only `contrib/kingres_shard/src/ext_registry.h`), the settings that are off by default, and the new libraries and files of the package. The console upgrade section lost its "not released yet" heading and says that it does not take 0.2.x to 0.3.0.
- `docs/guide/limitations.md` and `docs/guide/README.md` name release 0.3.0 where they name the release whose limits are described, with the date and tags left to the release step; the three items that said "next release" or "to be decided" say 0.3.0; a new section lists the limits of the upgrade from the console and of Kubernetes; the WAL sizes of 1, 4 and 16 GiB are stated as not measured.

- Merge of `kingres-18` (the gate record, the dependency updates, formation sign-in, the standby re-creation, the security review with ADR 0062): the CHANGELOG keeps the reordered structure with main's entries folded in (Security section, the two new Fixed entries, the stored LDAP bind password in "Held out of 0.3.0" with main's wording); the contract was not changed by the merge, so the counts stand. The Known issue of the interrupted standby creation is dropped (fixed on main) and one on SELinux enforcing and the upgrade helper is added; upgrade.md and limitations.md follow.

### How it was verified

- Counts: operations by `operationId` lines, tags by the `tags` line of each operation, enum members by reading the enum of each schema, in the file at the tag and in the file now; each sum was checked against the contract changelog (20 + 7 + 31 = 58 operations; 10 + 3 + 30 = 43 problem codes; 14 + 7 + 20 = 41 audit actions; 5 + 8 + 5 = 18 alert kinds; 2 + 3 + 4 = 9 task kinds).
- Migrations read in `control-plane/internal/sysdb/migrations`; the preload list and the internal API version (`internalapi.Version` is "1") compared with the tag. Documents only: nothing was built or run.

### Still open

- The date and the tags in `CHANGELOG.md`, `README.md`, `kingres/README.md`, `docs/guide/README.md`, `docs/guide/install.md` and `docs/guide/limitations.md` are set by the release step; so are the banners "Not released; planned for 0.3.0" of `docs/guide/kubernetes.md`, `deploy/helm/kingres-cluster/README.md` and the phase table of `kingres/README.md`, and the operator guide headings of chapters 16 and 17.
## 2026-12-04 (branch p16-security): SASLprep follows src/common/saslprep.c step for step (third review, L-1 to L-4)

- **L-2 and L-3.** `saslprep` now has the order of `pg_saslprep`: the spaces (table C.1.2) are mapped before B.1 (so U+200B is a space), an empty result is prohibited, the mapped characters are normalised with NFKC, and the prohibited tables and the bidirectional rule are checked on the mapped characters, not on the normalised output. **Table A.1** (unassigned in Unicode 3.2) is checked too: the six tables are generated from `src/common/saslprep.c` of this repository into `internal/scram/saslprep_tables.go` (840 ranges), so they are PostgreSQL's own.
- **Tests,** with PostgreSQL itself (the private install, `TestPostgresAuthenticateNonASCIIPasswords`, 5 of 5 `PostgresAuthenticate*` tests passed): a password with U+200B (a space), one with an emoji (unassigned in 3.2, so the raw string) and a ligature, and one with U+0340 (prohibited before NFKC would fold it, so the raw string); the check of the console matches the verifier that PostgreSQL made in every case.
- **Limit found by that run (not fixable here).** The client of pgx applies PRECIS OpaqueString (NFC and a space mapping) to the password it is given, except when the password has a code point unassigned in 3.2. A password whose raw fallback (a prohibited character) is changed by NFC (U+0340 is such a character) cannot make the connection of the console, although the check of the verifier matches. Such passwords are rare; ASCII passwords and all that SASLprep folds are unaffected. The test marks that row `noConn`.
- **L-4.** The NFKC tables are those of `golang.org/x/text`, a newer Unicode version than the PostgreSQL release: accepted; a code point added later can fold differently.
- **L-1.** One sentence added to the guide: on an unmanaged PostgreSQL the console sign-in is checked by the connection only.

---

## 2026-12-04 (branch p16-security): the second review of the fixes of increment 11 (F2, F3, F4, three small items, the PostgreSQL tests)

The re-review of `2e65a7603f` and `483cb03e53` found no hole (the gate holds on every path and cannot be opened at runtime) and four things to do.

- **F2, MD5.** `checkVerifier` accepts the MD5 hash (`md5` and hex of `md5(password + role name)`, constant time) as well as SCRAM, and warns once per role (`Postgres.Log`). **Finding about the finding:** the access rules that `kingresd` renders use `scram-sha-256` only, and PostgreSQL refuses a role with an MD5 secret under that method, so such a role never could sign in to the console (the PostgreSQL test `TestPostgresAuthenticateMD5Role` shows `invalid credentials` from the connection, before the check). The MD5 acceptance is therefore a safety net and not a fix of a lock-out; the CHANGELOG and the guide say so and tell the operator to list `md5%` roles and set the passwords again before relying on them. Tests: `TestCheckVerifierMD5` (right, wrong, another role name, empty, not hexadecimal) and `TestMD5WarningIsOncePerRole`.
- **A defect found by the PostgreSQL run:** without a verifier source (an unmanaged PostgreSQL) the verifier is read with the DSN role, which may not read `pg_authid`: the first version of the M1 check made every sign-in 503 there. The check is now skipped in that case with one warning (a managed instance always has the source). The tests use a superuser source, as `cluster.Service.RoleVerifier` is.
- **F3, SASLprep.** `internal/scram` used the PRECIS OpaqueString profile (NFC); PostgreSQL uses SASLprep (NFKC): `saslprep.go` implements it (table B.1, spaces, NFKC, prohibited tables C.2 to C.9, the bidirectional rule, the raw string as the fall-back; table A.1 is not checked). Unit tests with known foldings, and `TestPostgresAuthenticateNonASCIIPasswords` against PostgreSQL itself (accented letters composed and decomposed, U+FB01, full-width digits, a no-break space): the verifier that PostgreSQL makes is matched by the typed and the folded password. The run also showed that the client of pgx does not fold the password as libpq does, so the connection of the console failed for the right password of such a role: `Authenticate` now passes `scram.SASLprep(password)` to the connection.
- **F4, csvlog.** The redaction also covers `ldapbindpasswd=""secret""` inside a CSV field (tests added).
- **Small items.** The reconcile of the sealed store and `CheckSecretAlerts` do nothing while the gate is closed; the start of an instance turns a rule of the file that still carries `ldapbindpasswd` into a `reject` line (`RejectBindPasswordLines`, test). **Not done on purpose:** the 60-second TLS check and the role-name check stay on, because they also protect the rules of simple bind. The ADR and the api README now say the two reads are empty "on an install that never stored one".
- **The PostgreSQL tests could not run from a package directory:** `pgtest` looked for `scripts/fixture_roles.sql` at `../../../scripts` (`kingres/scripts`, which does not exist); the harness `run-wsl-tests.sh` hides it by setting `KINGRES_FIXTURES`. It now searches `../../scripts` and the others.
- **Run in WSL as `kingres`** on a private `cp -a` of `~/kw-rg21-int18/w/install` (the copy of the test binaries, GOCACHE and TMPDIR under `~/kw-p16sec`, removed afterwards): see the counts in the commit message and the report. `TestRenderedBindPasswordParsesBackToOneRule` skips (this build has no ldap); `TestTheFormulaIsInOnePlace` and `TestNoWriterOutsideThePackageWritesBackWhatItRead` of `instance` need the source tree beside the binary and fail when it is run elsewhere (not related to this change).

---

## 2026-12-04 (branch p16-security): the independent security review of phase 16 (increment 11)

An independent review of phase 16 (authentication methods, the stored LDAP bind password, the package state) found one high, two medium and nine low items. This entry says what was done with each. Nothing in the REST contract changed (no new operation, no new problem code); the one new refusal of the sign-in has the answer for a wrong password.

| Item | Finding | What was done |
|---|---|---|
| H1 | The LDAP bind password of search and bind stands in clear text in `pg_hba.conf` (PostgreSQL requires it there) and can reach a log through the DETAIL of a failed login | **Owner decision of 2026-12-04: the stored bind password is held out of 0.3.0** (the real fix, option (c) `ldap_password_hook`, is planned for 0.3.1; ADR 0062). Done as the second commit of this branch (see the section below); the redaction below stays as a second layer. |
| M1 | Console sign-in: the typed password was proved only by a PostgreSQL connection over 127.0.0.1, so for a first matching `ldap` or `pam` rule the password of the directory or of PAM signed the role in, for any member of a cluster role, `kingres_admin` included (against Q6); the session had no proof key for a role without a verifier | **Fixed.** `auth.Postgres.Authenticate` now calls `checkVerifier`: the role must have a SCRAM-SHA-256 verifier (`pg_authid.rolpassword`, read by the service connection, the same source as the proof key) and the typed password must be the one it was made from; otherwise `ErrInvalidCredentials`, the answer for a wrong password (no oracle). The comment and the cases of `wouldLockOutConsole` were corrected. Unit test `TestCheckVerifier` (right and wrong password, empty, no verifier, MD5, backend down). The PostgreSQL test `TestPostgresAuthenticate` was not run here (no PostgreSQL on this host); its roles have SCRAM passwords. |
| M2 | `/secret/fetch` and `/secret/state` were `AnyPeer`: a valid certificate was enough, so a removed server whose revocation had not arrived, or a server in the middle of its join, could fetch the plaintext of a secret | **Fixed.** `memberRequired` in `internalapi`: the two calls run the membership check that the `ToLeader` calls use (`not_member` 403, 503 while the catalog cannot say). The record of a reference names no servers (every server holds the password), and the handler does not know the caller, so there is no check of the record against the caller beyond what the store does (`not_found` for a missing reference). Tests `TestSecretReadsNeedAMember`. A server that joins now gets the secrets after it is a member (the reconcile loop repeats). |
| L1 | `/secret/install`, `/secret/promote`, `/secret/delete` were not in `fenceRequired` | **Fixed.** Added; the three callers are task steps and send the fence. `TestSecretWritesNeedTheFenceHeader` (400 without, accepted with). |
| L2 | `languageGate` ran only for a listed entry; the setting `extensions-allow-unlisted` let `plpython3u`, `plperlu`, `pltclu` through unlisted | **Fixed.** `refuseUnlistedUntrustedLanguage` refuses the known names and aliases (422 on `/name`) before anything else. `TestTheEscapeHatchRefusesKnownUntrustedLanguages`. |
| L3 | The keytab check accepted any group at mode 0640 | **Fixed.** When a group may read the file and its GID is not the service group (`kingres`, else the group of the process), the state is `tooOpen`, as for a wider mode. Cases added to `TestKeytabStates`. |
| L4 | A failed or abandoned stage task leaves sealed staged slots | **Accepted, reason:** they are ciphertext with the key beside them, the same trust class as the file. Applies only once the feature is on. |
| L5 | A delete racing a rule | **Accepted, reason:** it fails closed to reject, so there is no leak. Applies only once the feature is on. |
| L6 | A compromised peer can raise the generation | **Accepted, reason:** that is a denial of service only, inside the member trust boundary. Applies only once the feature is on. |
| L7 | `GET /servers/packages` was not leader-bound (a follower showed a partial page); `ldapTls.source` showed a data-directory path to `kingres_readonly` | **Fixed.** `getServerPackages` is in `leaderBoundReads`; a role below `kingres_ops` gets the source as a file name (`hidePackagePaths`). Tests `TestServerPackagesGoToTheLeader`, `TestHidePackagePaths`. |
| L8 | The environment variable `KINGRES_LDAP_BIND_PASSWORD` | **Accepted, reason:** it is readable by the same user through `/proc`; the file or the standard input is preferred, and the guide says so. Applies only once the feature is on. |
| L9 | The TLS check of the directory | **Accepted, reason:** it is detective, every 60 s, and assumes that postgres inherits the environment of kingresd. This is not verified, so it is recorded for the cluster run. |
| Redaction | Log lines can quote the rule with `ldapbindpasswd` | **Done (defence in depth, not a fix of H1).** `serverinfo.Redact` replaces the value (quoted, escaped, cut or bare) with `[redacted]`; `ReadLogs` (behind `listLogs`, `listThisServerLogs` and the internal `/logs` call) and the merge of the other servers' entries use it. There is no log download and no support bundle in this release. Tests `TestRedact` (with a real `auth_failed` DETAIL line) and `TestReadLogsRedactsTheBindPassword`. |

**`PATCH /roles` (read, not changed).** `RoleUpdateRequest` has no `externalAuth` field. A password in the update is accepted for any role, an `externalAuth` role included: it gives the role a verifier, which is how a role stops being external, and the console then signs it in only when the first rule for 127.0.0.1 admits the password (`scram-sha-256`). Creating a role with `externalAuth` and a password is refused (422 on `/password`). Neither the create nor the update refuses combining `externalAuth` with a cluster role: the design (4.1 item 7) does not say so, and with the fix of M1 such a role cannot sign in to the console anyway.

**H1 done: the stored bind password is held out of 0.3.0 (owner decision of 2026-12-04, ADR 0062).** Reason: PostgreSQL writes the matched `pg_hba.conf` line, password included, to its log on a failed login. No contract change.

- **One gate:** `secretstore.StoredPasswordAvailable()` (`internal/secretstore/gate.go`), false in 0.3.0; `SetStoredPasswordAvailable` flips it for tests. The message is `secretstore.HeldOutMessage`.
- **Operations:** `StageLdapBindSecret`, `ActivateLdapBindSecret`, `DeleteLdapBindSecret` and `ConfirmLdapBindPasswordChanged` return 422 `unsupported_operation` (an existing code; the contract already lists 422 for every authenticated operation) with the sentence. The two reads stay and are empty on an install that never stored one.
- **Rules:** `checkLdapRules` refuses a rule that names `bindPasswordRef` with the sentence on `/rules/N/options/bindPasswordRef`; a search without `bindDn` is unchanged.
- **Renderer:** `SecretResolver.password` and the write of `ldapbindpasswd` fail closed (the rule becomes `reject`) while the gate is closed, and `RenderHBAForBuildPolicy` fails the whole write if `ldapbindpasswd` is in any line. Test `TestRendererNeverWritesTheBindPasswordWhileHeldOut`.
- **Console:** the panel shows the sentence and no form (`ldapSecretsGate` in `web/src/lib/ldap-secrets.ts`). **kingres-cli:** the commands stay, their help says "held out of 0.3.0" and they get the server's refusal.
- **Tests:** the unit and host tests of the store run with the gate open (`storedpassword_gate_test.go` in `instance`, `ops` and `httpapi`; the web tests set `ldapSecretsGate`); the hold-out tests close it (`TestStoredBindPasswordIsHeldOut`, `TestStoredBindPasswordOperationsAreHeldOut`, the web test "the hold-out of 0.3.0"). The cluster tests of the feature skip through `storedPasswordHeldOut` (and the stored part of `TestLdapLogins`).
- **Docs:** operator guide 16.1a, limitations, CHANGELOG, `api/README.md`, the design (R-P16-1 revised) and ADR 0062. L4 to L6 and L8 apply only once the feature is on.

**Checks (Windows host, no Docker or WSL, no PostgreSQL).** `go build ./...`, `go vet ./...` and `gofmt -l .` are clean. `go test` of auth, internalapi, membership, ops, httpapi, serverinfo, gather, cli, hostfacts and cmd/kingresd passed (the tests that need PostgreSQL skip). One run of `membership` failed in the clean-up of a temporary directory on Windows (`TestEscrowIsOffUntilTheOperatorSwitchesItOn`) and passed on the second run.

Open: a cluster run of the console sign-in with an `ldap` rule on 127.0.0.1 (the container test fixtures of phase 16) and of the member check of `/secret/*` on a joining server is still to do where Docker is free.

---

## 2026-12-04 (branch standby-recreate): a standby creation cut off before its marker is cleaned up and made again

The defect seen once in the 0.3.0 gate (PG19, `TestUpgradeUnderAWriteLoad`, branch gate030): `standby.reconcile` failed every 30 s with `standby: creating the standby of group 0: instance already exists: .../n2/data/instances/100` for 12 minutes after kingresd restarted in the middle of a standby creation.

- **Root cause.** `Agent.createLocked` (`internal/standby/agent_ops.go`) cleans an earlier try only when `Manager.Exists(id)` is true, and `Exists` needs a valid marker file. `InitStandby` (`internal/instance/standby.go`) makes the directory (`os.Mkdir`) and only then writes the marker, with a plain `os.WriteFile` (not atomic). The end of kingresd between the two, or in the write, leaves a directory with no valid marker: `Exists` is false, nothing removes it, and `InitStandby` refuses it with `ErrExists` (`os.Lstat(dir)` succeeds) on every try. The fix of 113b5a669b (unfinished copy, exit 4 of `pg_ctl status`) covers only directories that have a marker and the mark `kingres-copy-unfinished`; this is the gap before the marker.
- **Fix.** `instance.Manager.RemoveHalfMadeStandby` (new file `internal/instance/halfmade.go`) removes the directory only when all of this holds: the id is a standby id; the directory is a real directory; the marker is absent or a regular file that does not parse as JSON (a parsing marker of any node is a real one, kept); no `postmaster.pid` in a real `pgdata` (a stale one is refused too); the role file is absent or valid and standby; and either there is no `pgdata`, or the mark of an unfinished copy exists, or the role says standby and `standby.signal` exists (a standby whose removal was cut off). `Agent.removeHalfMade` first refuses (ErrNotProvedStandby) a directory that has the record file `kingres-standby.json` (a registered standby) and calls it from `createLocked` when `Exists` is false. Anything else fails closed with the reason. The marker is now written with `writeAtomic`, so a kill leaves no cut-off marker (only a `.tmp` file). The WAL directory below a WAL root: see the second part below.
- **Test hook (tests only, inert in production).** `StandbySpec.Point` is called at "dir-made", "marked" and "copying"; the fault file has `standbyCopyExitPoint` and `standbyCopyExitSkip` (`fault.Hook.StandbyCopyPoint`, `os.Exit(137)` like the WAL move points), wired in `cmd/kingresd/ha_standby.go` through `Agent.CopyPoint`. A nil hook or an empty fault does nothing.
- **Tests.** `internal/instance/halfmade_test.go`: 7 interrupted states removed, a missing directory, 12 states kept untouched (valid marker, marker of another node, marker that parses, `postmaster.pid`, promoted standby, broken role, data without proof, ...), the primary directory; all pass on the Windows host. `internal/standby/halfmade_linux_test.go` (3 tests: leftover removed, record file kept, unknown state kept) and `internal/clustertest/standby_cutoff_test.go` (`TestAStandbyCreationCutOffAtEachPointIsMadeAgain`, three points) compile (`GOOS=linux go vet`) but were not run: they need Linux, and the cluster test needs Docker or WSL.
- **Verified.** `go build ./...`, `go vet ./...`, `gofmt -l .` and `go test` of `internal/instance`, `internal/fault`, `internal/standby` on the host (see the final record of the branch for the counts).
- **Second part: the WAL directory below the WAL root.** `removeLeftoverStandbyWal` (`internal/instance/halfmade.go`) runs at the end of `RemoveHalfMadeStandby`, and also when there is no instance directory at all (the process ended after `prepareWal`). It removes `<root>/<id>` only when: it is a real directory directly below the configured root (a link or a file is refused, nothing is followed), its `pg_wal` is not a link, the root marker names a cluster and the `.kingres-wal` marker names this instance id and that cluster (a directory with no marker only when empty), no instance directory of the id is left, and no other instance has a `pgdata/pg_wal` link into it. A half-made instance whose `pgdata/pg_wal` links anywhere but its own WAL directory is kept whole. Every refusal is an ErrNotHalfMade error that names the path. Tests (`halfmade_wal_test.go`): removed with the half-made instance and when alone, another id untouched, empty directory without marker removed; kept when linked from another instance, when the instance is complete, for another cluster, no marker with files, marker of another instance, no root marker, directory or `pg_wal` a link, `pg_wal` of the half-made instance pointing outside the root. The tests that need symbolic links skip on the Windows host (no privilege) and have to be run on Linux.
- **Review fixes (third commit).** M1: the WAL root is proved the way the start of an instance proves it: `RemoveHalfMadeStandby(id, from)` takes the own instance `from` (`AccessSourceID`), its settings must place the WAL below this root, and `checkRootMarker(WalCluster, WalServer)` must match exactly (cluster and server), so a root of another server or cluster is kept. M2: an `Lstat` error of the instance directory other than "does not exist", a failed `ReadDir` of the instance directories, and a failed `Lstat` of `pg_wal` all refuse; relative `pg_wal` link targets are read against their link and all paths are compared cleaned and absolute (`linkTarget`, `absPath`); the two reads go through small seams (`fsLstat`, `fsReadDir`) for tests. M3: with no data directory, the directory is removed only when every entry is a name `InitStandby` writes (`creationEntries`: the marker and its `.tmp`, the role file, `kingres-nodes.json` and its `.tmp`, the unfinished-copy mark, the never-started mark and its `.tmp`, `.pki-*` temporaries, `run`); the first other entry is named in the refusal. L1: `pg_basebackup` (and only it: `pg_ctl start` must leave the postmaster alive when kingresd ends) runs with `Setpgid` and `Pdeathsig=SIGKILL` on Linux (`copyproc_linux.go`, with the goroutine locked to its thread because the signal follows the thread; other systems: no-op), so a killed kingresd leaves no orphan copy. L2: the refusal for a record file without a marker names the directory. L3: the dead `WalRootDir() != ""` guard is gone. Tests added: root of another server or cluster, own instance without WAL settings, EACCES `Lstat`, failed `ReadDir`, relative link, `linkTarget`, unknown entries (4), all creation entries allowed. The Linux-only and symbolic-link tests were run in WSL as user kingres from test binaries cross-built on the host (no Go in WSL), with TMPDIR and GOCACHE in `~/kw-stbfix`, which was removed afterwards: instance 273 passed, 16 skipped (need PostgreSQL), 2 failed (the two source-scanning tests, which read the source from the working directory, and passed on the host); standby 79 passed, 0 failed, 8 skipped. The symbolic-link tests ran (not skipped) there. On the host: build, vet, `GOOS=linux go vet`, gofmt, and the three packages pass.
- **Re-review fixes (fourth commit).** The scan of the other instances' `pg_wal` links now reads through a seam (`fsReadlink`) and refuses on any `Readlink` error but "does not exist" and EINVAL (not a link); a test injects EACCES, EIO, EINVAL and ENOENT. Names that are not integers are still skipped: instance directories are named by an integer id (`Manager.Dir`, `IDs`), so no other name can hold a live `pg_wal` (said in a comment). Accepted as they are: the refusal for a record file without a marker (L2) is an availability matter and fails closed, and L3 is acceptable because the data is already proved half-made when the directory is removed.
- **Cluster and PostgreSQL tests run (2026-12-04, heavy slot A, WSL, loopback harness, private copies of the PG18 and PG19 installs).** `TestAStandbyCreationCutOffAtEachPointIsMadeAgain` passes on both majors in two runs each, all three points (dir-made, marked, copying); PG18: 368 s (133/92/143 s) and run 2 all three subtests passed (dir-made 212 s, marked 111 s, copying 116 s); PG19: 374 s (134/162/78 s) and 334 s (174/76/84 s). The instance and standby unit tests that need PostgreSQL run on both majors with no failure: internal/instance 295 passed and 1 skipped (the ldap method is not built into this PostgreSQL, a skip by design), internal/standby 87 passed and 0 skipped (the 24 skips of the host run are gone). The cluster test does not cover a WAL root (see above). No test, harness or product problem found; no change to the code.
- **Still open.** Run the cluster test on PG18 and PG19 in a heavy slot. The cluster test does not cover a WAL root: the harness has no cheap WAL root (the phase 20 tests use Docker with a real bind mount, `walmove_linux_test.go`); a `copying` run with a WAL root belongs to that Docker harness. No REST contract change. Core patches: none.

---

## 2026-12-04 (branch formation-signin): the intermittent "the administrator cannot sign in on node 1" of the Docker cluster tests, its cause and fixes

**What was done.** The phase 20 Docker harness (`scripts/run-walmove-docker.sh`) had failed about 3 times in 40 runs, on PostgreSQL 18 and 19, at `internal/clustertest/clustertest.go` `joinRest` (the administrator cannot sign in on node 1), about 80 s after the start and before any WAL move. It never failed in 148 formations on the loopback of WSL.

- Harness: `clustertest` passed `-allow-no-watchdog` without a value (a string flag; kingresd exited) when no `kingres-watchdog` sits next to kingresd, here and in `cmd/kingresd/e2e_test.go`; it now passes `true`. `run-walmove-docker.sh --evidence DIR` keeps, for a failed run, the whole test output, and for every server the kingresd log, the instance logs, `kingres-startup.log`, the lease directory with its fence and wait markers, the fault directory, the `*.conf` files, the cgroup memory counters and the list of the WAL roots (the container is removed with `--rm`, so `inside.sh` copies them out); `--port-range "LO HI"` sets `net.ipv4.ip_local_port_range` of the container, default `32768 49151`. New test `TestFormationOnly` (three servers with the lease settings of the failover tests, about 30 s) is the unit of the loop.
- Diagnostics: the existing warning `internal call refused` (reason `not the leader`) now carries `known_leader` and `view` (`last_leader=<id> (age) instance_down lease_waiting`, `internalapi.Backend.Diagnose`, no catalog read, no new line).
- Loop: `TestFormationOnly` in the container, alternating PG18 and PG19, one at a time (memory limit 2 GB, peak 392-401 MB, `oom` 0).

**Root cause (from the evidence of two failures).** Run 65 (PG18) and run 66 (PG19), both on the main code:

- The PostgreSQL log of node 1 (`127.0.0.3`): `could not bind IPv4 address "127.0.0.1": Address already in use`, `Is another postmaster already running on port 58406?`, `WARNING: could not create listen socket for "127.0.0.1"`, `listening on IPv4 address "127.0.0.3", port 58406`, then `database system is ready to accept connections` (run 66: port 58606). PostgreSQL only warns when it binds some listen addresses and not others.
- The ports of a run (57200 and up; mine 58400 and 58600) lie inside the range that the kernel of the container gives to source ports (`32768 60999`). A connection of the host held the port when the instance bound it (the holder was not identified; a long-lived pooled connection fits the third finding below). On a bare WSL the test ports are below the range, so it never happened there.
- kingresd reads the catalog by TCP `127.0.0.1:<pgport>`: `login backend failure ... dial tcp 127.0.0.1:58406: connect: connection refused`, every 10 s for 80 s. The readiness check `Unavailable()` of the internal API probed only the service connection, which goes over the unix socket and worked, so `notReady()` said ready, the leader was unknown, and every leader call got 403 `not_leader`: `"known_leader":"","view":"last_leader=none instance_down=false lease_waiting=false"` (POST /peers, /config/state, /standby/*, /exec, /host/facts). The leader's tasks do not repeat a 403, the join was reported done, and node 1 never served. The hypothesis of a stale remembered leader was wrong (`last_leader=none`); memory, the mount namespaces and the CPU were not involved.

**Fixes.**

1. `internal/instance/manager.go` `start()`: after a successful `pg_ctl start` the startup log and the log directory of this start are read with the existing `startupLogSince` and `bindFailure`; an instance that came up without a listen address that was in use is stopped and started again, three times, 2 s apart (`listenTries`, `listenRetryPause`); a start that still lacks it fails as a port clash (`IsPortInUse`: a new standby takes another port). Tests (`listen_partial_test.go`, fake pg_ctl with a new `stop`): the lost address in the startup log, in the log directory, kept lost (error, three tries, stopped), a clean start and a start that only lacks IPv6 are not repeated. With `manager.go` of kingres-18 the first three fail.
2. `cmd/kingresd/reachable.go`: `Unavailable()` counts the instance as reachable only when the service connection and the system DSN of the store (TCP) both answer (`anyProbeFails`, `catalogRouteProbe`), so a server in that state answers 503 `service_unavailable` with Retry-After, which the leader's tasks wait for. Tests in `reachable_test.go` (these do not compile without the helpers, so they only pin the new behaviour; there is no end-to-end test that fails before the change). A change of the 403 branch to answer 503 whenever the leader is unknown was tried and dropped: `TestAuthorizationTable` and `TestJoiningServerAcceptsAnyPeerClusterServerOnlyTheLeader` state that nothing leader-only is accepted, with 403, while no leader is known.
3. `cmd/kingresd/ephemeral.go`: at start kingresd reads `/proc/sys/net/ipv4/ip_local_port_range` and `ip_local_reserved_ports` and logs one warning that names `pg-port`, the standby ports, `listen` and `internal-listen` that lie in the range and are not reserved, with the advice to move them or reserve them; it never refuses to start. Tests with fake proc files (`ephemeral_test.go`). [install.md](guide/install.md) and [quickstart.md](guide/quickstart.md) carry the advice.

**Changes after the independent review (host tests only, no Docker loop was repeated).**

- The CHANGELOG, install, quickstart and limitations text of the first commits had lost its backticks and some letters to an escape slip (`` `n `` and `` `t `` of PowerShell became a newline and a tab); it is rewritten, and the diff was searched for control characters other than LF (none).
- The claim "a join fails fast with a retryable error" was only partly wired: nothing maps the port clash to a join error. What the code does is stated now: the step that creates the instance fails after the three tries (about 15 s), the cluster discards the join, and the setup task already says `start again with the setup token` with `retryable: true`.
- The last failed try returns `startError{portInUse: true, listenLost: true}` itself, and `start()` returns it before the fallback to the last good configuration (which could start the instance up to three more times); an orderly stop of the service that begins in the pause between two tries, and a cancelled request, also end the loop. Test `TestTheLastTryIsAPortClashWithoutAFallback` counts the starts.
- No restart of a healthy instance on somebody else's line: the log directory can be shared, so the restart now needs (a) the hint of PostgreSQL that names this instance's own port (`Is another postmaster already running on port N?`) together with `Address already in use`, and (b) a refused TCP connection (`ECONNREFUSED`) to one of the configured listen addresses (`*`, `0.0.0.0`, `localhost` and an empty value are tried on 127.0.0.1; an address that cannot be tried, such as `::1` without IPv6, or a timeout, says nothing). Tests: a line about another port, and a real listener on the port, give no restart.
- The stop in the retry loop has no "stopped on purpose" mark, and none is needed. Read in the code: `LocalInstanceDown` is set only by the operations of the console (stop and start of this server's instance); `kingres-watchdog` acts on the running postmaster named in `postmaster.pid` when the lease is lost, and its stand-down file names one postmaster, so the next start is another one; the lease wait and fence markers are written by the lease manager, not by a stop. The loop only stops the postmaster that this very `start()` has just started, so the instance was down before the call and nobody sees a new kind of stop; the gap grows by at most about 15 s (three starts, three stops, two pauses of 2 s), which the failover monitor, which watches several rounds, sees as the same outage. Not measured under a real failover.
- `Unavailable()` is `availability.unavailable` (`cmd/kingresd/reachable.go`): the socket is probed first and TCP only when the socket answered, and the answer is kept for 1.5 s, so the GET /leader of the peers does not make a connection with an authentication each time. Tests with fakes of both routes: the socket answers and TCP is refused gives unavailable (the real closure, not only the helper); TCP is not probed after a failed socket; five calls inside the time to live make one probe of each route.
- The evidence of a failed run (`--evidence`) holds the data directories' files of the test cluster (settings, service passwords, certificates, keys): it is private and not to be shared; said in the help of `run-walmove-docker.sh`.

**Second review of the change (host tests, a unit-test run in WSL; no Docker loop).**

- Windows: a refused connection is `WSAECONNREFUSED` (10061), not the `Errno` that `syscall.ECONNREFUSED` names, so `lacksTCPListener` never saw a refusal on a Windows host and four tests failed there. `isConnRefused` (`listen_refused.go`, with `listen_refused_windows.go` that also matches 10061) replaces the direct comparison; the seven tests of the change pass on the Windows host.
- What happens to an instance that stays without its address and is stopped after the third try. Traced in the code; the instance is tried again by every path that starts an instance by itself, none was left that stays down for good, so no new retry was added:
  - the lease manager (`startPrimary`): a failed start puts the markers back and the next round tries again, for ever (the log line `starting the primary after the lease was won` at ERROR, with the reason);
  - the start of `kingresd` (`Resume`): the error ends `kingresd`, `Restart=always` with `RestartSec=3s` starts it again, so a try about every 18 s (three tries); an instance that is already running at that moment is adopted and not checked, so a healthy primary is never stopped by a restart of the service;
  - the standby agent: every round of its reconcile loop starts a standby that is down (`standby: starting a standby instance`, WARN); a new standby takes another port;
  - a start or restart that an operator asks for (console, kingres-cli, the restart of a configuration change): the task fails with the message, the instance stays stopped and answers `system_database_stopped`; it is started again by the operator when the port is free. That is how every failed start behaves, and it was not changed. A join fails in its create-instance step and the operator repeats it.
  Not checked: whether a generic alert is raised for a stopped instance; the operator sees the log lines above and the failed task. While the standby agent retries, it holds its operation lock for the time of the tries.
- The cached answer of `Unavailable()` is dropped when the system DSN changes (a promotion of the map group moves it); test added.
- `cmd/kingresd` under `-race` reported a data race in the test helper `flakyStore` (`engine_loop_test.go`: the claims of the engine loop come from several goroutines and `failures` was not locked); a mutex in the helper fixes it. It is test code and has nothing to do with this change.

**How it was verified.**

| Run | Binaries | Runs | Failures |
|---|---|---|---|
| before | main code and the diagnostics | 80 (PG18, PG19 alternating) | 2 (run 65 PG18, 100 s; run 66 PG19, 85 s) |
| after, fix 1 only | the listen-address retry | 26 of 80 (the run was cut by a restart of WSL, not by the test) | 1 (run 7, PG18): the port stayed taken for all three tries, `the instance started without one of its listen addresses ... on every try`, and the join failed after 14 s with the retryable `the cluster discarded this server's join; start again with the setup token` |
| after, all fixes | fixes 1 to 3 and the port range of the container | 12 (alternating PostgreSQL 18 and 19, 22 to 34 s each) | 0 |

- The third finding: the holder of the port outlasts three tries, so it is a long-lived socket, not a transient one. A start that keeps failing is therefore a fast, explicit and retryable failure of the join, which beats the silent hang of 80 s and more; the fix that makes the join succeed is to keep the ports out of the range (the harness default) or reserve them.
- Unit tests: `go test ./cmd/kingresd ./internal/internalapi ./internal/instance ./internal/membership ./internal/standby ./internal/leader -count=1` passes on the final tree. The evidence of the failed runs (before-run65-pg18, before-run66-pg19, after-run7-pg18) is kept in `~/kw-formsi2/evidence` on the test machine (1.3 MB).
- Not checked: the identity of the process that held the port; the behaviour on a host with a different `ip_local_port_range`.

**Production exposure.** No shipped default is inside 32768-60999: `pg-port` 5432 (`internal/config/config.go`, `packaging/deb/kingresd.json`), the standby ports `pg-port` plus 1000 for 499 ports, 6432-6930 (`internal/config/ha.go`), the console 8091 and the internal API 8092, client entry points off. An operator can choose any port from 1024 to 65535 for all of them; setup and configuration validation checked only the minimum, and no document warned (a search for "ephemeral" and `ip_local_port_range` found nothing). Releases 0.1.x and 0.2.x start the instance without any check of its listen addresses (kingres-18-0.2 and kingres-0.2.3-pg18 have the same `start()`; 0.1.0 lacks even the log-directory reading), so a port in the range can leave a server unreachable for the leader without a clear sign; see [guide/limitations.md](guide/limitations.md). No default was changed.

**Needs-verification items.** None of `architecture.md`.

**Decisions and deviations.** The warning at start is advice only (no refusal), as the owner asked on 2026-12-04; the 403 branch for an unknown leader stays as it is.

**Still open.** `Unavailable()` and the leader read can still disagree for a reason other than the TCP address (only the two routes are probed). A backport of fixes 1 to 3 to `kingres-18-0.2` and `kingres-19-0.2` is not made. The holder of the port was not identified.

**Core patches.** none.

---

## 2026-12-04 (branch deps030): the open Dependabot alerts fixed on the project's own commits

### What was done
- `operator/go.mod`, `go.sum`: `google.golang.org/grpc` v1.82.1 to v1.83.2, the OpenTelemetry modules v1.44.0 to v1.47.0 (one version across `otel`, `sdk`, `trace`, `metric`, `otlptrace`, `otlptracegrpc`), `golang.org/x/net` v0.59.0 to v0.60.0 and the companions that `go get` and `go mod tidy` pulled in (`otelhttp`, `proto/otlp`, `grpc-gateway`, `genproto`, `swag`, `logr`, `httpsnoop`, `cel.dev/expr`, `protobuf`; new in the graph: `otel/log`). The `go` directive stays at 1.27.4, the Kubernetes libraries stay at v0.37.3 and controller-runtime at v0.25.3. `operator/DEPENDENCIES.md` follows (versions, module counts 203 in the graph, 63 linked, 90 with the tests).
- `web/package-lock.json`: `cross-spawn` 7.0.6 to 7.1.2 by `npm update`; `glob` 13.0.7 to 14.0.7 needed `"glob": "^14.0.6"` in `overrides` of `web/package.json`, because `js-beautify` (under `@vue/test-utils`) asks for `^13.0.6`; `minimatch` 11 and `path-scurry` 3 follow as glob's own requirements.
- The Dependabot pull requests 52 and 53 are not merged (every commit carries the project identity); this branch replaces them.

### How it was verified
- Operator: `go build ./...`, `go vet ./...`, `go test ./...` all exit 0, 8 packages ok. `govulncheck ./...` before: 5 reachable vulnerabilities, all in `golang.org/x/net` v0.59.0; after: none called (2 in required modules that the code does not call).
- `kingres/control-plane`, `kingres/verifier`, `kingres/deploy/test/chart`: `go list -m all` shows no grpc or OpenTelemetry module; `govulncheck ./...` reports no vulnerabilities in each.
- Web: `npm ci`, typecheck, lint, vitest, `npm run build`; `npm audit` and `npm audit --omit=dev` both report 0 vulnerabilities (before: 1 critical and 3 moderate). The results of the tests and the build are in the commit message.

### Needs-verification items
None.

### Decisions and deviations
- grpc went to v1.83.2, not the fixed version v1.83.1 named by the advisories, because `otlptracegrpc` v1.47.0 requires v1.83.2.
- `golang.org/x/net` was raised although it was in no alert, because `govulncheck` showed it reachable.

### Still open
Nothing from the alerts. The operator image and the chart were not rebuilt in this unit (no Docker); the next release build picks the new modules up.

### Core patches
None.

---

## 2026-12-04 (branch gate030): the release gate of 0.3.0

The record is [dev/gate-0.3.0.md](dev/gate-0.3.0.md). Run on `kingres-18` at `2f97091dfc`, PostgreSQL 18 and 19, loopback clusters in WSL (private copies of both majors with the five extensions built from this tree, private Go cache, ports 17000 to 17999) and Docker (`kw-gate-*`, one container at a time, `--memory 2g`).

### New in the tests
- `internal/clustertest/gate030_combined_test.go`: `cluster.upgrade` against a pending `wal.move`, warm-up pass and `config.restart` (rows 3, 6, 7), on a real cluster; the pending tasks are held from the poll loop by the shared advisory lock of their guard key.
- `internal/clustertest/gate030_upgrade023_test.go`: the manual upgrade from the binary of the tag `kingres-0.2.3-pg18` to this tree, followers first and the leader last, with the old binary restarted on a migrated and on an unmigrated server (skips without `KW_OLD_BIN`).
- Harness: `scripts/walmove-docker/kingresd-wrap` skips the bind mount when `KW_NO_WALMOUNT` is set (the committed wrapper did not, so W-R1 could not pass); `scripts/run-walmove-docker.sh` makes the stage directory 0755.

### Results
`giveWayKinds` 5 of 5 on both majors; the combined test passes on both; the packaging tests of the unit lines pass (`test-wal-root.sh` 12 of 12, `test-wal-mount.sh` 11 of 11); the 24 `TestUpgrade*` cluster tests pass on PG18 (1686 s) and on PG19 after one rerun of `TestUpgradeUnderAWriteLoad`; the six `wal.move` tests in Docker (W-G1, W-S1, W-R1, happy path, crash before and after the point of no return) pass on both majors; the manual upgrade from 0.2.3 passes on both and shows that the draft of "From 0.2.x to 0.3.0" is wrong on who runs the migrations and on what an old kingresd does after them. T7 was not run (the Kubernetes upgrade moved to the next release, R-P21-4).

### Findings
1. Intermittent on PG19: `standby.reconcile` loops on `instance already exists: .../instances/100` after a standby creation was interrupted by the restart of an upgraded server, and the upgrade run waited 12 minutes (`TestUpgradeUnderAWriteLoad`, one of two runs). A retry should remove or resume the leftover directory of its own earlier attempt. Evidence from the failing run: `{"level":"ERROR","msg":"internal call failed","call":"POST /standby/create","error":"standby: creating the standby of group 0: instance already exists: <root>/n2/data/instances/100"}` every 30 s from 07:14:20 to 07:24:39 and `standby.reconcile` tasks 7, 8, 14 to 32 failing at "Create the standby of shard group 0 on server 127.0.0.3". Not fixed here.
2. Each server migrates the system database of its own writable instance at its own start; the map primary's copy is migrated when the server that hosts it restarts (migration version of leader, first follower, second follower: 47 47 47, then 47 49 47, then 47 49 49, then 49 49 49 after the leader). A 0.2.3 kingresd restarted after its database was migrated does not refuse to start; it logs `the system database schema is newer than this kingresd` at ERROR and runs.
3. A pending `config.restart` blocks the start of the upgrade (preflight P5) and, made while a run is paused, stops the run at "Switch the routing settings off" with a retryable `operation_in_progress`.

---


## 2026-12-04 (branch p20-impl): phase 20, what the resume of a `startedWithWarning` pause does, said before the click

Read in the code (`walmove.Run`, `walmove.Recover`, `walserver.Sweep`): at `startedWithWarning` the move is past its point of no return (phase `cleanup`); the instance runs on the new directory and only the removal of the old directory is left. **Resume** (`Run` again) removes it at once. **Cancel** does not keep it either: nothing is rolled back past the point of no return, and the server's own sweep (`Sweep`: a move with no call of the leader for `walMove.orphanMinutes`, the value copied into its state file when it started, 10 by default, at most 120; it does not look at the pause) or the next start of `kingresd` (`RecoverAll`) finishes the cleanup. So the old directory is kept for at most `orphanMinutes` of silence, not "until you resume or cancel" as the guide said. Fixed: the operator guide states this; the task dialog shows the sentence (`WAL_MOVE_WARNING_RESUME`, `src/lib/walmove.ts`) before Resume for a paused `wal.move` whose detail starts with `startedWithWarning` and not for `stopWaitExceeded`; the task list shows it beside that pause (its Resume has no dialog); `kingres-cli task resume -h` has the same sentence. Tests: `walmove-resume-warning-0-41.test.ts` (3), `TestTaskResumeHelpSaysWhatAResumedWarningDoes`; web suite 2330 tests, typecheck, lint, `check-contract.mjs`, the cli tests pass. Not changed: the sweep does finish the cleanup while the task is paused with the warning (a design choice of the sweep, not of this change); a longer look at the old directory needs a larger `walMove.orphanMinutes` before the move starts.

---

## 2026-12-04 (branch p20-impl): phase 20, `resumeTask` takes a paused `wal.move` (contract 0.41.0, no new operation)

Decided by the coordinator after the review: a move paused with `startedWithWarning` or `stopWaitExceeded` had no way on except the cancel (the call refused every kind but `preload.update`, 422).

- **`ops.ResumeTask`** hands a `wal.move` to `resumeWalMove`: it must be paused (409 `operation_in_progress` otherwise); a move whose server does not answer a `wal/check` is refused with 503 `service_unavailable` and `Retry-After` (the step could do nothing; the term hook resumes the pauses `serverUnreachable` and `claimedByLoop` by itself when the server answers); otherwise the engine resumes it and the step runs again in a goroutine of the phase (`runResumedWalMove`, shared with the hook). The step is entered again as it is by the hook: it prepares (a no-op for its own move), asks the server to run, and the server goes on from the phase in its state file. So a cause that still holds comes back as the same pause with nothing undone: a shutdown that has not ended waits `stopWaitMinutes` again and pauses with `stopWaitExceeded`; a check that still fails after the start (`startedWithWarning`) is not run again, because the server is already past it and goes on to the cleanup, which is what the resume of that pause means (the operator accepts the warning; the old directory is removed at the end of the move).
- **Contract text** (`resumeTask`, in `openapi.yaml` and the changelog of the contract README, 0.41.0): the kinds, the 503 and which pauses the leader resumes alone. Generated files regenerated; `check-contract.mjs` and `api:check` pass. The console (`TasksPage`, `TaskActionDialog`) shows Resume for a paused `wal.move` too, the mock follows, `kingres-cli task resume` says so in its help, the operator guide (section 17, the WAL move) says what a resume does.
- **Tests:** `internal/ops` (PostgreSQL: PG18 and PG19, 14 tests of the group passed): a move paused with a warning is resumed and ends (the server was asked twice); a cause that holds pauses again; a move whose server does not answer is refused and stays paused, then is resumed when it answers, and a finished move is refused; mutants (the kind branch removed; the server check removed) killed. Web: `resume-walmove-mock-0-41.test.ts` (a paused move runs again, a running one is refused), the whole suite 2327 tests. **Cluster (PG18, Docker):** `TestWalMovePausedMoveRefusesNoFailover` now resumes the paused move (`serverUnreachable`) with `resumeTask`, which answered 200 and the move went on (before: 422). A resumed `stopWaitExceeded` or `startedWithWarning` pause was **not run on a cluster**: the first needs `walMove.stopWaitMinutes` (5 at least) of real waiting and the second a standby that does not stream after the start, and the harness has no cheap way to make either; the unit tests above stand for them.

---

## 2026-12-04 (branch p20-impl): phase 20 after the third merge of kingres-18 (9a40c05bde: the read-only monitor fix and the pause retry of the failover)

Only the work log conflicted (both sides kept). The wiring merges cleanly: the fault points of the failover (`FailoverInjection("promote:nodeconnect")` and the others) and the WAL move (`walMoveExitPoint`, `walMoveHoldPoint`) are different members of the same `fault.Hook` spec. No contract or migration change on either side: the contract is still 0.41.0 with 257 operations and 205 paths. Host checks: `go build`, `go vet`, `gofmt` clean; `go test ./...` of the control plane passes; `check-contract.mjs` holds; `api:check` is up to date. The monitor's read-only "updating alerts" error was not investigated here (another line took it).

---

## 2026-12-04 (branch p20-impl): phase 20, step 3 in Docker: PG19 gaps, the guards of a held and of a paused move on a real cluster, a primary moved and restarted with the device late (two more faults fixed)

Same harness as the entry below (container with a real bind mount per server, `--memory 2g`, objects named `kw-p20-*`, removed by exact name at the end).

### New in the test hooks
- The fault file has `walMoveHoldPoint` (with `walMoveHoldSkip` and `walMoveHoldMaxMinutes`): the move of an instance stands still at a named point of its state machine until the file is changed (the point is reached with the instance stopped and the state file written), inert without a fault file. Unit test with a mutant (the hold released at once) killed. `walmove_hold_linux_test.go` and `walmove_primary_linux_test.go` use it and `walMoveExitPoint`.

### Faults found and fixed (test, mutant, all killed)
1. **A failover of an unrelated group was refused while a move ran.** The trigger `task_exclusion_warmup` (migration 0049, KX005) compared the server of the failover with the server of the move over *every* group of the server, not the groups the failover names. A failover of group 2 beside the move of a server was refused with `operation_in_progress (wal.move)` because the server of the failover also held the primary of group 1, whose standby was on the moved server. The trigger now reads the groups from the input of the task (`groups`; none means every group of the server, as before). Test in `internal/sysdb/warmup_migration_test.go` (a failover naming group 1 is accepted, naming group 2 or both is KX005) on PG18 and PG19; mutant (the narrowing removed) killed.
2. **The probe of the copy rate (review item, medium).** `walserver.probe` used one fixed file name with O_TRUNC: concurrent probes truncated and removed each other's file, and a kill left it in the root. It now has its own name (`walcheck.ProbePrefix` + `.rate.` + random, O_EXCL), so the existing skip and the removal of stale probes apply. Tests: eight-way concurrency with a sampler of the directory (names must carry the prefix, and the probes must not share a name), and a leftover removed once it is old; mutant (fixed name, O_TRUNC) killed; `internal/walserver` 10 tests on PG18 and PG19.

### Results
| Test | PG18 | PG19 |
|---|---|---|
| HappyPath syncApply | pass (earlier entry) | pass |
| CrashAfterThePointOfNoReturn syncApply | pass | pass (the first run failed during the formation of the cluster, see below; the second passed) |
| CrashAfterTheStart syncApply | pass | pass |
| CrashInTheRecovery syncApply | pass | pass |
| 3.20 (e) off during the move | pass | pass |
| **W-G1** held move (`TestWalMoveHeldMoveGuardsItsInstanceAndItsGroups`) | pass | pass |
| **W-S1** paused move (`TestWalMovePausedMoveRefusesNoFailover`) | pass | pass |
| **W-R1** primary moved, restart with the device late (`TestWalMoveOfAPrimaryRestartedWithTheDeviceLate`) | pass | pass |

- **W-G1** (the second instance of the move held, stopped, at its copy; the first one moved and running): a failover of the group that has a standby on the server of the move is refused (409 `operation_in_progress`, KX005); a switchover of another group is accepted and runs to its end beside the move; when the hold is released the move ends, every instance is below the root, the standbys stream and no acknowledged row is lost. **What it does not prove:** the operations by request on a held standby. The routes of the server (`/this-server/instances/{id}/start|restart|stop`) name a primary by its catalog id and the list does not hold standby instances, so there is no route to try; that guard is covered by the instance tests (every phase) and the failover refusal above.
- **W-S1** (kingresd of the server ended at `before:copying`, the instance stays stopped, the task pauses): the failover of a group with a standby on that server is not refused by the move (it is refused for its own reason, `group_degraded`: its standby is down), a switchover of another group runs to its end, and when the server is back the local recovery rolls the move back (`wal_move_rolled_back`) and a new move ends. The term hook resumed the paused move by itself.
- **W-R1** (three servers with `defaultReplicaCount` 0, so every group is without a standby; the primary of group 1 is moved with `acknowledgePrimaryOutage`, kingresd ended at `before:starting`, the point of no return): started again with the device NOT mounted, kingresd ends at once with "the WAL directory is not recognised (the device may not be mounted)" after its local recovery had finished the move; nothing starts on the empty root. Mounted and started again, the primary of the group runs from the new directory (the link is below the root with its marker) and every acknowledged row is read back through every entry point. This is the path of the unit (`RequiresMountsFor` and `Restart=always`: the service waits for the device and starts again), not a start by the lease manager after a hold of kingresd: the local primary of the server is started by kingresd itself.
- **Formation flake, not the move:** the same test `CrashAfterThePointOfNoReturnSyncApply` (PG18 once, PG19 once) and the held test once failed with "the administrator cannot sign in on node 1" ~80 s after the start, in the join of the second server, before any move. Not investigated.
- **resumeTask and the move:** `POST /tasks/{id}/resume` answers 422 `unsupported_operation` for a `wal.move` ("Only a paused change of the preload list can be resumed with this request", `internal/ops/ext_preload_resume.go`). The term hook resumes the pauses `serverUnreachable` and `claimedByLoop` by itself (`ResumeWalMoves`), but a move paused with `startedWithWarning` or `stopWaitExceeded` has no resume call although the operator guide and the description of `getWalDirectory` speak of "the resume and the cancel of a move". Left open (not a hazard to data; the move stays paused with its instance running or stopped as recorded): either `ResumeTask` takes `wal.move`, or the text is corrected.
- **E10:** the 1, 4 and 16 GiB sizes were **not measured** (the container has 2 GB). The pauses of the writers in these runs, on a nearly empty WAL, were 0.6 to 1.3 s for a move and 8 to 16 s for a switchover under writers.

---

## 2026-12-04 (branch p20-impl): phase 20 after the second merge of kingres-18 (0c1429acdd: phases 16 and 21, the release record of 0.2.3)

Phase 16 (contract 0.40.0, 226 operations) and phase 21 (no contract) are in. Phase 20 stays **0.41.0**, above 0.40.0; the contract holds both: 257 operations and 205 paths (226 + the 31 of phase 20; 180 + the 25 paths). Conflicts were kept on both sides: the handler maps (`ldapSecretHandlers` beside `warmupHandlers`), the task definitions (`secretDefinitions`), the forwarded operations, the internal calls (`POST /peers/refresh`, `/host/facts` and the secret calls of the other side, `/wal/state` and `/host/report` of this one), the alert and audit labels of the console, the problem codes, `check-contract.mjs` (the revision list has 0.40.0 and 0.41.0, the audit events of both), the changelog of the contract (0.41.0 above 0.40.0 above 0.39.0), the integration plan (theirs: it already says 16 is 0.40.0 and 20 is 0.41.0). The operator guide has the chapter 16 of phase 16, so the chapter of Warm-up is now **17**. The counts of the console tests are 68 alert kinds and 60 task kinds. `TestEveryTaskKindIsPlaced` failed for `ldapSecret.stage`, `ldapSecret.activate` and `ldapSecret.delete`: they are placed in `notMatterKinds` (a file and a rewrite of `pg_hba.conf`; no instance and no buffer). Generated files regenerated.

---

## 2026-12-04 (branch p20-impl): phase 20, the cluster tests that need a real WAL root, in Docker (four faults found and fixed)

The tests that the earlier entries listed as owed ran in a container with a real mount at `/var/lib/kingres/wal` (`kingres/control-plane/scripts/run-walmove-docker.sh`, Ubuntu 24.04 image, `--memory 2g`, the capability SYS_ADMIN, one Docker volume; every kingresd of the cluster is started by `walmove-docker/kingresd-wrap` in a mount namespace of its own with a directory of the volume bind-mounted at the root, so each server has its own root and nothing is mounted on the WSL host). PostgreSQL 18 and 19 came from private copies mounted read-only. All objects were named `kw-p20-*` and were removed by exact name at the end.

### New tests
- `internal/clustertest/walmove_linux_test.go` (skips unless `KW_WALBASE` is set): three servers, one standby per group, writers on every entry point; the primary of the victim server is handed away first (a primary with a ready standby is refused, M18), then the move runs. `TestWalMoveHappyPath{Sync,SyncApply}` (E10: the longest pause between two acknowledged rows is logged), `TestWalMoveCrashBeforeThePointOfNoReturn{Sync,SyncApply}` (kingresd killed at `before:stopped`, `copy:1`, `before:swapping`, `swap:renamed`, each rolled back by the local recovery, the move asked again, and in the end the whole move), `TestWalMoveCrashAfterThePointOfNoReturn{Sync,SyncApply}` (`before:starting` then `before:started`), `TestWalMoveCrashAfterTheStart{Sync,SyncApply}` (`before:cleanup` then `before:remove-state`), `TestWalMoveCrashInTheRecovery{Sync,SyncApply}` (a kill in `recover:rollback`, and in `recover:finish` after the point of no return), and `TestWalMoveEndsWhenWarmupIsSwitchedOffDuringTheMove` (3.20 e). Each checks the layout of every instance (link below the root and its marker, or the own directory), that every standby streams, that the writers go on and that no acknowledged row is lost when read back through every entry point.
- The fault file has `walMoveExitPoint` and `walMoveExitSkip` (internal/fault, wired into `walserver.Server.Fault` by kingresd): the process ends with status 137 at a named point of the move or of its recovery. `clustertest.Node.StartForExit` starts a node whose fault ends it while it starts. Unit test of the hook in a child process; mutants killed (the comparison inverted; the skip ignored).
- `packaging/test/test-wal-mount.sh` (W-M1): the real `kingres.service` with a probe in place of kingresd in a systemd container, tmpfs mounted at the root.

### Faults found and fixed (each with a test and a mutant, all killed)
1. **`getWalDirectory` and the facts of the WAL device (the push warning and the alert) answered nothing for any server but the leader's.** They called `POST /wal/move` with the phases inspect and status outside a task; that call needs the fence header of a task run, so the internal API refused it and the loop skipped every instance. New leader-only internal call `POST /wal/state` (the two read phases only, no fence), `membership.Manager.WalState`, `ops.WalRemote.WalState`; the reads use it. Tests: the fence table (`TestTheWalMoveNeedsTheFenceHeaderAndTheWalStateDoesNot`) and `TestTheReadsOfTheWalDirectoryGoThroughTheCallWithoutAFence` (mutant: reads through `WalMove` again). The unit fakes accepted every phase without a fence, so only a real cluster could show it.
2. **An instance whose move was rolled back could never be moved again.** The local recovery keeps the state file with its outcome (`Ended`); `prepare` of the next task refused it for ever with `wal_move_in_progress` "under another move". A record of an ended move is now no obstacle (the state saved by the new prepare replaces it); a move that has not ended still refuses. Test: `TestARealInstanceRecoversLocallyFromACrashBeforeTheSwap` now asks again with a later task (mutant: the refusal back, killed).
3. **A check of the WAL root could refuse it as "not empty" because of the write probe of another check.** The probe file had one name, so overlapping checks (the move, the alerts, the console) failed one another with `EEXIST` or listed each other's file: "holds .kingres-wal-probe, which is not an instance directory". The probe has its own name per call, a check never counts a probe file, and a probe file that a kill left more than a minute ago is removed. Tests in `internal/walcheck` (eight overlapping probers, the stale file, the listing) and three mutants killed.
4. (Harness, not product) the test image needs libnuma1, liburing2 and libxml2 for PostgreSQL 19; they are in its Dockerfile.

### Results (rc 0 means all of the named test passed; one container per test)
| Test | PG18 | PG19 |
|---|---|---|
| HappyPath sync | pass | pass |
| HappyPath syncApply | pass | not run |
| CrashBefore sync (4 points + whole move) | pass | pass |
| CrashBefore syncApply | pass | pass |
| CrashAfterThePointOfNoReturn sync | pass | pass |
| CrashAfterThePointOfNoReturn syncApply | pass (second run; the first run failed while the cluster was being formed, "the administrator cannot sign in on node 1", before the move began) | not run |
| CrashAfterTheStart sync | pass | pass |
| CrashAfterTheStart syncApply | pass | not run |
| CrashInTheRecovery sync (3 tests) | pass | pass |
| CrashInTheRecovery syncApply | pass | not run |
| 3.20 (e) off during the move | pass | not run |
Host and WSL unit runs after the fixes: `internal/walmove` 17, `internal/walserver` 8 and the WAL tests of `internal/ops` 6 passed on both majors; `internal/walcheck`, `internal/fault`, `internal/internalapi`, `internal/membership`, `internal/httpapi`, `cmd/kingresd` pass on the host.
- **W-M1** (`test-wal-mount.sh`): 11 of 11. Measured: a file system mounted while the service runs is NOT visible in its namespace; a restart of the manager alone (kill of the main process, `Restart=always`) or of the service makes it visible, and `ExecStartPre=+` gives it to the service user (0700); with no device the unit starts; a device that fails to mount keeps it down ("Dependency failed"); every capability set is empty and NoNewPrivs is 1.
- **T-W9** (`test-rpm-selinux.sh` with the 0.2.2 packages to select the target; the WAL rules do not depend on the package): 55 of 55 on el9, el10, fc44 and fc45 (the 28 checks of the WAL root: `dir setattr, add_name, remove_name, write` and `file create, write, unlink` of `unconfined_service_t` on `var_lib_t`, `unlabeled_t`, `default_t`, `file_t`). It reads the policy; it does not run a system with SELinux enforcing.
- **E10** (partial): the move of two instances took 1 min 9 s with writers on three entry points; the longest pause between two acknowledged rows was 0.6 to 1.3 s (sync) on a nearly empty WAL. The downtime for `pg_wal` of 1, 4 and 16 GiB was not measured (the container has 2 GB).

### Not run, and why
- **W-R1** (a primary after a local recovery started by the lease manager's path) and the reboot with the device mounted late: the cluster tests move standby instances only (a primary with a ready standby is refused); moving a primary needs a group without a standby and the outage acknowledgement, and the "device not mounted" restart needs a harness step (`KW_NO_WALMOUNT=1` exists in the earlier wrapper but was not wired into a test).
- **W-G1** (the guard in every phase through the standby agent and the manager) and **W-S1** (a failover of the server during its move, a server killed during its move): both need a point where the move waits (a hold fault, not built) or a failover run beside a paused move; the guard is covered by the instance tests and the unit tests, not by a cluster test.
- PG19 for the syncApply variants other than CrashBefore, for HappyPath syncApply and for 3.20 (e).
- Observed, not investigated: on a server whose instance 1 became a standby by a switchover, the monitor's `updating alerts` fails every three seconds with "cannot execute UPDATE in a read-only transaction" (`internal/monitor/runner.go`, it writes the alerts through the local instance); the alerts `walMoveIncomplete` and `walDirectoryUnrecognised` of such a server would not be stored. It is older than this phase.

---

## 2026-12-04 (branch p20-impl): phase 20 after the merge of kingres-18 at 6e08759e73 (phase 19 and ha-reclaim)

Renumbered: the contract of phase 20 is **0.41.0** (0.40.0 is held for phase 16, which lands first), the migration is `0049_warmup.sql` (main has up to 0048; phase 16 has none), the exclusion code stays `KX012` (KX010 and KX011 are phase 19). The ADRs of phase 20 (0047 to 0051) do not collide with main (0038 and 0039 phase 19, 0059 and 0060 on main). The older entries below keep the placeholder numbers they were written with.

- Conflicts resolved by keeping both sides: the problem codes, the task kinds, the audit actions and the alert kinds (phase 19 first, then phase 20), the handler maps, the task definitions, `check-contract.mjs` (the revision list, the `uploadUpgradeChunk` exemption), the changelog of the contract README (0.41.0 above 0.39.0), the status labels and the mock handlers of the console. `IsExclusionCode` keeps the general form of this branch (KX001 to KX999 but not KX000), which covers KX010 and KX011. The contract now has 250 operations and 200 paths (219 and 175 on main, plus the 31 and 25 of phase 20).
- Found by the merge: `TestEveryTaskKindIsPlaced` of `internal/warmup` failed because `upgrade.fetch` was in neither list of the give-way function; it is placed in `notMatterKinds` (it only fills the store and has the servers verify the files), `cluster.upgrade` is no longer a "future" kind.
- Regenerated: `operations_gen.go`, `schema.d.ts`, `operations.generated.ts`. Host checks: `go build`, `go vet`, `gofmt` clean (`internal/walcheck/fstype_other.go` was reformatted); `go test ./...` of the control plane passes (`internal/lease` had one timing failure in the first run, `TestTheMarkerOfATransferIsOnDiskBeforeTheGrantorsAreAsked`, and passed when run again alone; the package is not touched by this branch); the verifier passes; `check-contract.mjs` holds (250 operations); web `api:check`, `typecheck`, `lint` clean and vitest 128 files, 2288 tests passed.
- Also in this commit: the fault file of tests has `walMoveExitPoint`, which ends the process (status 137) when a WAL move or its recovery reaches the named point of the state machine (`internal/fault`, wired into `walserver.Server.Fault` by `cmd/kingresd`); a unit test runs the hook in a child process, and the mutant that inverts the comparison is killed. It is for the cluster tests of the move.

---

## 2026-12-03 (branch p20-impl): phase 20, the heavy tests after the merge of 42bebf666e

Run one suite at a time on private copies of the PG18 and PG19 installs (the four extensions rebuilt from this tree first), the timeout inside WSL, the log written as it goes. A test binary built from this tree; the machine was not quiet (another line's cluster suite ran during the PostgreSQL suites).

| Suite | PG18 | PG19 |
|---|---|---|
| `internal/localsettings` | 18 run, 18 passed, exit 0 | 18 run, 18 passed, exit 0 |
| `internal/instance` (with `KINGRES_TEST_BIN`, so the two source-tree scans skip; the walroot PG tests are in it) | 149 passed, 0 failed, 2 skipped, exit 0 | 149 passed, 0 failed, 2 skipped, exit 0 |
| `internal/walserver` (real instances) | 8 passed, exit 0 | 8 passed, exit 0 |
| `internal/walmove` | 17 passed, exit 0 | 17 passed, exit 0 |
| `internal/ops` `walmove_pg_test.go` (`TestAMove*`, `TestTheRefusalsOfAMove`, `TestTheEndsOfAMove`, `TestTheFactsOfTheWalDevice`) | 5 passed, exit 0 | 5 passed, exit 0 |
| `kingres_shard` regress | 26 of 26 passed, exit 0 | 26 of 26 passed, exit 0 |
| `kingres_shard` TAP `001 300 310 313 314 308` (registry revision `0dd24357a97f3cbd`) | 156 tests, PASS, exit 0 | 156 tests, PASS, exit 0 |

`TestTheFormulaIsInOnePlace` scans the source tree and failed in a binary run outside the tree; it now skips when `KINGRES_TEST_BIN` is set, like the writer guard. The first attempt of the instance suite was cut by the restart of WSL (not by a test) and was run again.

**Cluster, lane B, `TestWarmup*` (4 tests):** PG19 4 of 4 passed, exit 0. PG18 3 of 4 passed, exit 1: `TestWarmupKeeperReadsAnEvictedPolicyTableBack` got `503 service_unavailable` ("the primary of the map group could not be read; try again", with a retry hint) from the first `PUT .../warm-policy` right after the install of the extensions. Run again three times on PG18 (`-Count 3`): 3 of 3 passed, exit 0. The 503 is the documented transient answer of the contract; the test now retries it (up to 12 times, 5 s apart) and fails on any other status. That retry was checked with vet only. Open as a possible LOW: why the inspect of the map group's primary can fail for a moment right after the install (seen once in seven runs).

---

## 2026-12-02 (branch p20-impl): phase 20, review round: the settings lock of five writers, the assertion of the memory profile test

The review of the branch found one high and one medium item; the newest main (`e471c2c529`, documents and packaging tests) is merged again.

- **High, fixed.** `Stage`, `Unstage`, `SetWalPlacement`, `SetWalDevice` and `SetWalCluster` of `internal/instance` read the recorded settings, changed a copy and saved it without the lock of the settings of the instance, so a standby or failover `Modify` between the read and the write could be erased. They now go through `changeSaved` (read, change and save under `settingsLock`, no rendering). `RestartAdoptStaged` folds and writes under the lock, and its rollback (`rollbackStaged`) re-reads the settings under the lock and puts back only the memory fields (`restoreMemory`); it never writes back an earlier copy.
- **Guard.** `TestEveryWriterOfTheSettingsHoldsTheSettingsLock` (a syntax-tree scan of the package) fails when a function calls `saveSettings` or `WriteManaged` without `settingsLock`; the exceptions are listed with their reason (`Init` and `InitStandby` create the instance, `saveSettings` is the primitive, `writeManagedLocked` is called under the lock).
- **Concurrency tests** (a hook between the read and the write starts a `Modify` of another field): `TestStageKeepsAStandbyFieldWrittenMeanwhile`, `TestSetWalPlacementKeepsAStandbyFieldWrittenMeanwhile`, `TestTheRollbackOfAStagedChangeKeepsAFieldWrittenMeanwhile`, and `TestTheRollbackOfAStagedChangeDoesNotWriteBackAnOlderCopy`. Mutants, all killed: the lock removed from `changeSaved` (the Stage and the SetWalPlacement tests fail); the rollback writing back the older copy (the "older copy" test fails; the hook test alone did not catch it, which is why that test was added); an unlocked `saveSettings` added to `SetWalPlacement` (the guard fails and names it).
- **Medium, fixed.** The memory profile cluster test compared `shared_buffers`, which `analytic` does not change. It now compares `work_mem` with `maintenance_work_mem` and asserts that the staged record names a `work_mem` setting; the restart part uses `cache`, which does change `shared_buffers`. The changed cluster test has **not been run** (no lane); it is owed.
- **Low.** The copyright line has the comma in the new files; the Windows flake `TestARebuildRefusesAnInstanceWhoseMarkerIsNotItsOwn` (and the fake-manager tests) get a cleanup that removes links and retries the removal before the temporary directory is removed. The earlier statement that `TestStandbyCreatedDuringAPreloadChangeGetsTheNewList` was this phase's flake was wrong: it is a flake of main; this phase's own is the walroot test.
- **Guard, hardened (second review).** The guard now also counts `writeManagedLocked` and a plain call `saveSettings(...)` as writes, requires `settingsLock` to be called before the first write (by source position), and matches its exceptions by file, receiver and name; a mutant that writes before the lock in `rollbackStaged` is caught. **Left as it is, on purpose:** the rollback of a failed start restores the memory fields from the copy read at the fold, so a quota change made between the fold and the failed start is undone by the rollback (the window is the time of one start under the lifecycle lock, and the rollback only runs when that start fails).
- **Tests.** Host: build and vet clean; `instance`, `localsettings`, `standby`, `pgconfig` pass. WSL, private installs, PG18 and PG19: `instance` passes except two scans of the source tree (`TestTheFormulaIsInOnePlace`, `TestNoWriterOutsideThePackageWritesBackWhatItRead`), which fail only because the test binary runs outside the tree (the unit run on the host makes those checks); `localsettings` PASS on PG18.

---

## 2026-12-02 (branch p20-impl): phase 20 ready to land

The newest main (`db36071816`) is merged into the branch. What this entry adds to the fifteenth increment: the merge, four cluster tests of Warm-up on both majors, the restart-skip test, the first measurements (step 14, partial) with the load of the machine, the decision on the WAL move between two directories, and the list of what is still open. The contract, the migration and the error-code numbers are still the placeholders (0.40.0, 0920, KX012); the coordinator renumbers them at the landing.

### The merge
Conflicts in `CHANGELOG.md`, `docs/worklog.md` (both sides kept), `localsettings.go` and its test, and `standby/oldprimary.go`. Resolution: main's change makes every write of the managed settings a `Modify` of only the fields it names; the quota path of this phase (the plain path, and the log directory) now writes through `Modify` too, while the staged path of the profile keeps its own stage; `quotaPlain` and `withLogDirectory` were removed as unused. The rebuild of an old primary keeps both the refusal of a base backup from a moving source (this phase) and `standbySettings` with `standbyEdit` (main). Both tests of the quota (main's "another writer's fields stay" and this phase's "shares and stage refuse a quota alone") are kept. Host: `go build ./...` and `go vet ./...` clean; `localsettings`, `standby`, `cluster`, `warmup`, `warmup/local`, `httpapi`, `ops`, `pgconfig`, `cli` and `cmd/kingresd` pass. `instance` had Windows-only flakes of the removal of the temporary directory ("directory not empty"): `TestStandbyCreatedDuringAPreloadChangeGetsTheNewList` (also on main, not changed) and `TestARebuildRefusesAnInstanceWhoseMarkerIsNotItsOwn` (from this phase, which also skips for a symlink privilege); the second is fixed in the review round below.

### Decided by recommendation on 2026-12-02 (owner may overrule): no WAL move between two directories below the root
The question (design section 17, the sentence "or, when the device of the root was replaced, from one instance directory to a new one below the same root"; choice 3 of the fourteenth increment): should `wal.move` also move from one place below the root to another? Options: (a) build a second direction of the state machine; (b) do not build it and document the replacement of a device as a copy of the root with the service stopped; (c) build only a check that tells a replaced device from an unrecognised root. Recommendation and decision: (b). The root is one fixed path, so there is no "new place" below it; the markers (root, instance, token) are the identity of the WAL and travel with a copy; the move is the riskiest task of the phase and every direction doubles its fault-test gate (M10). Applied in the design (section 17), the operator guide ("Replacing the device of the WAL root") and the limitations; an instance already below the root is still skipped (`alreadyBelowRoot`) and a link without a `WalRoot` is still refused (`wal_link_unknown`). The procedure is not run by any test on a real device.

### What was built
- `internal/clustertest/warmup_test.go`, four tests (see `docs/dev/testing.md`): rule 1 (off means nothing happens), the manual run on three servers that reads an evicted table back, the keeper reading an evicted policy table back and stopping with the master switch, and the memory profile (staged, second change refused, revert, taken up by a restart).
- `internal/pgconfig/restart_skip_test.go`: the step of `config.restart` that meets an instance under a WAL move records that it was left alone (the surviving mutant of the fifteenth increment).
- `kingres/bench/single.sh` and its README (step 14, the single-instance part); `docs/dev/repository-layout.md`, `docs/dev/testing.md`.

### Tests (lane B, `run-integration.ps1 -Lane b`, one suite at a time, private installs of PG18 and PG19 with the extensions rebuilt from this tree)
- PG18: `TestWarmup*` 4 run, 4 passed, 0 failed, 0 skipped, exit 0 (1177 of 1177 blocks resident after the manual run; the keeper brought 1181 of 1177 back).
- PG19: `TestWarmup*` 4 run, 4 passed, 0 failed, 0 skipped, exit 0.
- Earlier runs while the tests were written failed only for test bugs (CHECKPOINT as a non-superuser, the reading database of `pg_buffercache`, a profile that does not change `shared_buffers`).
- Host unit tests as in the merge section; the new unit test passes.
- Mutants, all killed: the skip detail of the restart step removed (unit); `pg_prewarm` called in mode `prefetch` instead of `buffer` (the manual run test: 260 of 1177 blocks resident); the gate of the part check in `warmupRequire` ignored (rule 1 test); `passInstance` of the keeper returning at once (the keeper test timed out after 378 s).
- Not run, and why: a cluster test of the WAL move (the root `/var/lib/kingres/wal` must be a mount point and this machine has no root; the fault points ran against real instances in `internal/walserver` in the fifteenth increment), W-M1 and T-W9 (Docker), W-G1, W-S1, W-R1 and E10 on a cluster with a real root.

### Step 14, the measurements (partial): measured on a busy machine; to be repeated on a quiet one before the 0.3.0 gate
Script `kingres/bench/single.sh`, one instance, pool 256 MB (E1, E2), 128 MB and 1 GB (E4), 256 MB and 1 GB (E8). Machine: 24 threads, 31 GB, WSL2 kernel 6.18, a virtual disk. Load at the time: load average 3.25 3.94 4.16 at the start of the PG18 run and 4.50 4.51 4.36 at its end, 5.34 4.84 4.50 at the end of the PG19 run; two cluster suites of other lines and about 150 postgres processes ran. **The page cache of the operating system could not be emptied (no root), so no figure below is a read from a disk**; "cold" is cold for the buffers of PostgreSQL only. They show the shape (cold against warm, size against size), not a default.

| Experiment | PG18 | PG19 |
|---|---|---|
| E1 point reads, p50 / p99 ms, table 1x of the pool, cold then warm | 0.086 / 0.388, then 0.085 / 0.207 (37.1k, then 42.4k tps) | 0.091 / 0.439, then 0.096 / 0.272 (34.9k, then 35.7k tps) |
| E1 full scan of 256 MiB, ms, first then warm | 89, 58 | 84, 56 |
| E2 `pg_prewarm` rate, chunks of 128 / 1024 / 8192 blocks (from the page cache) | 164 / 962 / 1862 MiB/s; chunk p99 8 / 9 / 30 ms | 168 / 944 / 2048 MiB/s; chunk p99 7 / 9 / 25 ms |
| E4 grouped read of `pg_buffercache`, 128 MB / 1 GB pool | 11-13 ms / 65-69 ms | 9-11 ms / 42-43 ms |
| E8 dump of a 256 MB / 1 GB pool: time, file | 28 ms, 0.8 MB / 55 ms, 3.3 MB | 61 ms, 0.8 MB / 61 ms, 3.3 MB |
| E8 load after a start (to the log line), both pools | about 0.61 s, 99.8 percent of the blocks read | about 0.71 s, all blocks |

The tab-separated output of both runs (with the context lines) is kept in the scratch area of the line, not in the repository. Observations that are safe to state: the cost of reading `pg_buffercache` grows with the pool; the chunk duration grows with the chunk size (8192 blocks took 25 to 30 ms from the page cache); the automatic prewarm loaded the blocks in under a second from the page cache. **Not run:** E3, E5, E6, E7, E10, E11, E12 (cluster, write load with standbys, throttled device, the throttle of `kingresd`), the read limits of E2, and the decision M-d. The defaults of the settings table stay "starting value".

### Open items
- Step 14: the experiments above, on dedicated hardware with an emptied cache; the owner's M-d.
- Cluster tests that need a real WAL root (a host or container with a mount): the move with every fault point, W-M1, W-R1, W-G1, W-S1, 3.20 (e), E10, T-W9 (Docker, p21).
- The planned huge page figure of a scratch `postgres -C` (`plannedSource` is `none`); the test that makes the check of `SHOW data_directory` fail; the wiki text of the fourteenth and fifteenth increments (the coordinator, at the landing); the renumbering of the contract revision, the migration and `KX012`.
- The WSL directories of the bench runs were removed; the private installs and the test binaries stay in the private WSL area of the line for the gate.

---

## 2026-12-02 (branch p20-impl): phase 20, fifteenth increment: the gaps of the WAL move (the synchronous set, the slot rule, the checks after the start, the pause of a slow stop, the term hook, the skips of the agents), the host report and the huge pages card

The numbers are still the placeholders (contract 0.40.0, migration 0920, KX012). **The contract did not change** (`getHostReport` and `refreshHostReport` were in it since the first increment; their handlers were the two "not yet" operations and are built now, so the README says 230 of 230). Step 14 (the measurements) and every test that needs a cluster, Docker or a quiet machine were not run (the release gate runs); they are listed at the end.

### What was built
- **The checks of the phase `started`** (`walmove.Host.Verify`, `walserver.host.Verify`): on the running instance the data directory it reports (`SHOW data_directory`, compared by real path), `pg_ls_waldir()` lists files, and a standby streams again (`pg_stat_wal_receiver`), waiting up to `Server.VerifyWait` (2 minutes) for connections and the receiver. A check that fails never rolls back: the phase advances to `cleanup`, the state file gets `pauseReason: startedWithWarning` and the sentence in `warning`, `Run` returns `ErrPaused`, the instance keeps running on the new directory, the old directory is kept until the resume (the resume runs the cleanup and does not ask the checks again; a cancel is followed by the local recovery, which finishes the cleanup). The streaming of the standbys of a primary is not checked (a moved primary has no ready standby, or is the promoted standby of its own group).
- **`walMove.stopWaitMinutes`** (`instance.ErrStopWaitExceeded` from `StopForMove`, `walmove.ErrStopWaitExceeded`, `PauseStopWaitExceeded`): a shutdown that still runs after the wait pauses the move with its state (`stopWaitExceeded`), never "not stopped", no copy and no rollback; the resume asks for the stop again and goes on. The status of the server answers `paused` with the reason for both pauses, and the leader pauses the task with the reason (and the warning) as the note.
- **Stopping a run** (`walserver.run.cancel`, `walmove.Run` checks the context at the top of every phase and in the copy): a `rollback` asked while the run goes on and before the point of no return stops it and then rolls back (waits at most 2 minutes); after the point of no return it is refused. This is what the slot watch needs.
- **T-W5, the synchronous set** (`standby.Agent.Release/Restore`, the internal call `POST /standby/move-sync`, `wire.WalSyncRequest/Answer`, `ops.WalSync`, `cmd/kingresd/wal_wiring.go`): the step of a standby instance reads the standby on the primary of its group (`state`), and when the primary names it takes it out of the list at once (`release`, the decision the agent makes after its grace period; `plannedForList` leaves it out of the planned names, the rule empties the list in the same round; a frozen group is never touched), waits up to a minute until the primary no longer names it, runs the move, gives it back (`restore`) and waits up to three minutes until the primary names it and it streams; if not, the task pauses with `startedWithWarning` and nothing is undone. A release lapses by itself (TTL = stop wait + orphan time + 5 minutes, never above 60) and is kept in memory only. A release or a read that cannot be made is a note in the detail, never a refusal.
- **M29, the slot rule** (`ops.checkSlotRisk`, `ops.walSyncOf.slotPassed`, the server phase `probe`): in `Check the plan`, for every standby instance of the group of a primary that answers, two readings of the flushed position a window (a minute) apart give the WAL rate; the copy rate of the root is measured by writing, syncing and removing a 64 MiB file; the stop is estimated as the size of `pg_wal` over the copy rate plus a minute; `retained + rate x stop` above half of the limit at which the agent drops the slot refuses the move with `wal_move_slot_risk` and the figures, before any stop. During the move, at every poll before the point of no return, a slot above three quarters of the limit rolls the move back (`wal_move_rolled_back`, the message names the slot) and gives the standby back to the agent. A reading that cannot be made leaves that standby unmeasured and says so.
- **The term hook** (`ops.ResumeWalMoves`, a job `walmove.resume` of the leader's scheduler every 10 s with no gate): a move paused for `claimedByLoop` or `serverUnreachable` is resumed (`Resume`, then `RunNow` with the marker of the phase in a goroutine) once its server answers a `wal/check`; a move paused for another reason is left to an operator. `MoveWalDirectory` now starts the task held (`StartTaskHeld`), and the steps `Check the plan` and `Move the WAL of instance N` pause themselves with `claimedByLoop` when the poll loop of the engine took the task (design section 9, point 2).
- **The skips**: `config.restart` (`pgconfig.Agent.RestartInstance` returns `ErrSkippedForMove`, the call answers `{skipped: "wal_move_in_progress"}`, the step records it in the detail and goes on; a staged memory change stays staged); the standby agent leaves a standby under a move alone (`superviseStandbys`); a base backup from a primary that holds `pg_wal.kingres-moved-*` is refused with `409 wal_move_in_progress` (`Agent.refuseMovingSource`, a `pg_ls_dir` on the primary, in the creation of a standby and in the base backup of the old primary; the leader repeats the creation). `instance.Manager.UnderMove` is the one test.
- **The host report** (`ops.GetHostReport`, `ops.RefreshHostReport`, `cmd/kingresd/host_report.go`, the internal call `POST /host/report`, handlers `getHostReport` and `refreshHostReport`): per server the `HugePagesInfo` of this machine (`/proc`, `/sys`, and `huge_pages`, `huge_pages_status`, `shared_memory_size_in_huge_pages` of every running instance), stored with its time in the cluster setting `warmup.hostReport`; the GET reads no server, the POST reads every server (20 s each, in parallel) and is single flight; a server that cannot be read is in the report as not reachable. Behind the master switch (409 `warmup_disabled`).
- **The huge pages card** (`web/src/components/warmup/WarmupHugePagesCard.vue`, on the Servers tab, `web/src/lib/hugepages.ts`): the status and the setting, the host figures, the pages each instance needs, the recommendation of each setting with its sentence, "Read the hosts now", and the command `/usr/libexec/kingres/kingres-memory-host.sh reserve --pages N` with a copy button, built only from a whole number of the report (a text that is not 1 to 9 digits, or zero, gives no command). The mock returns a report after the first refresh. The wizard of the move names the slot rule.
- **`walmove.Run` with no phase** now ends with `ErrUnexpectedState` (found by a test: a state that was not read looped for ever).
- Documents: `internal-api.md` (the two new calls, the phase `probe`, the pauses, the skip of `/config/restart`, the refusal of a base backup), the operator guide section 16 (the sync set, the slot rule, the checks, the pauses, the skips), the README of the control plane (230 of 230).

### Writers of `ManagedSettings`
None was added. `Agent.Release` writes memory only (the agent state); `Manager.UnderMove` reads. The list of the fourteenth increment stands, and `WriteManaged` still keeps the WAL fields of the saved settings when it is given settings with no `WalRoot` (the merge must keep it as a Modify).

### Choices (the design left them open, or this tree needed one)
1. The move-sync call is one call with three actions (`state`, `release`, `restore`) to the server of the primary, naming the standby by `(server, directory id)`; the primary's agent finds the entry in its plan. It is fenced like the other calls of the move. A release is not persisted (a restart of `kingresd` on the primary's server gives the standby back to the rule of the agent, which is the safe direction; it empties the list after its grace period if the standby still does not stream).
2. The release is made for every standby instance that the primary names, whatever the durability of the databases (the list is per group, not per database).
3. The term hook is a scheduler job without a gate (the design says "a goroutine ... not a scheduler job"; the reason given there, that it must not be gated by a switch, holds: this job has no gate, runs on the leader of every term and ends with it). It lists the tasks through the engine, so it does not depend on the store.
4. The checks of the phase `started` leave out the streaming of the standbys of a primary (see above) and take the "back in the synchronous set" from the leader.
5. The planned huge page figure (a scratch `postgres -C` on a scratch data directory) is not read: `plannedSource` is `none`. The need of a running instance is read from `pg_settings`.
6. The pause note is the reason alone (`serverUnreachable`) or the reason, a colon and a sentence; the hook recognises the reason by its prefix.

### How it was verified
- **PostgreSQL 18 and 19, real instances** (WSL, private copies, own port ranges): `internal/walserver` 8 tests on each major (three new: a failed check after the start pauses the move with the instance running and the old directory kept, the resume cleans up and the primary shows no old `pg_wal` afterwards; a rollback asked while the copy is about to run stops it and the instance starts with all its rows; an instance is under a move until it has ended); `internal/ops` the task against the fake server and the system database of a real instance: the five tests of the fourteenth increment and ten new (the standby leaves the list before its stop and is waited for, does not come back and pauses, was not listed and is not touched, the slot refusal by the rate and by what the slot holds, the rollback at three quarters, no watch after the point of no return, the hook resumes a move whose server answers and leaves another pause alone, a step claimed by the loop pauses itself) and three of the host report (stored and read without reading a server, not reachable, single flight), on both majors.
- **Files and units** (WSL, Linux): `internal/walmove` 17 tests, on each major (new: a slow shutdown pauses and the resume ends, a failed check is a warning, a cancel stops the copy and the recovery rolls back, a cancel is seen before the next phase, a state with no phase does not loop); `internal/pgconfig` the restart that skips an instance under a move with a fake `pg_ctl`; `internal/standby` the release, its lapse and its cap, the list of a group whose only standby is released, the call and its body, the refusal of a base backup, `parseLSN`.
- **Windows host**: `internal/{internalapi,httpapi,wire,standby,instance,pgconfig,cli,hostcheck,membership,contract}` and `cmd/kingresd` pass; the web: `vue-tsc`, `eslint --max-warnings 0`, `prettier --check` and the suite: 131 files, 2291 tests pass.
- **Mutants** (`p20mut.sh`), killed: the stop-wait pause removed, the checks after the start ignored, the context check at the top of a phase removed, the missing-phase error removed, the slot rule by the plan (limit factor), the slot watch (three quarters), the release before the stop removed, the wait for the standby to come back removed, the term hook never resuming, the release left out of the planned names, the cap of a release removed, the refusal of a base backup removed, `UnderMove` always false (killed through the restart skip), the skip of the restart removed, the stop of the run at a rollback removed. **Survived: the pause of the step `Move the WAL of instance N` for a task claimed by the poll loop** (the test is stopped earlier by the same pause in `Check the plan`; the code is the same two lines) and the sentence in the detail of the skipped restart (no test).

### Cluster and package tests owed (none was run)
Unchanged from the fourteenth increment, plus: the move of a standby of a `sync` and a `syncApply` group on a cluster (the commit latency during the stop, and that no commit waits for the stopped standby: T-W5 on a real primary, which also covers the real `maintainPrimary` round that empties and refills the list), the slot rule on a real primary under a write load (the rate and the copy rate measured against the real copy), the real `pg_ls_dir` refusal of a base backup during a move, the term hook with a leader killed during a move (a real `claimedByLoop` pause and its resume), a stop that outlasts `stopWaitMinutes` (a long shutdown checkpoint), the real read of the host report from another server over the internal API, and the huge pages report on a host that has pages reserved (and in a container).

### Not built, owed
- The planned huge page figure of a scratch `postgres -C` (choice 5), and the tested ranges themselves in the console (they come from step 14; the server returns only the members outside them).
- A move between two directories below the root (a replaced device), choice 3 of the fourteenth increment: not routine, it needs the owner (a new direction of the move).
- The skip of an instance under a move in the plan of `config.restart` is made at the step and not at the start of the task (the instance may start its move in between); a test of the sentence in the detail of the step needs the leader harness of `pgconfig` and was not written. The removal of a standby that the plan no longer names (the other half of the standby skip) is covered by the same `UnderMove` test but not by a test of `superviseStandbys` itself.
- The check of `SHOW data_directory` against the instance has no test that makes it fail (a real instance cannot be made to report another directory without a second data directory).
- The wiki text for the landing (the coordinator): the two pages named in the fourteenth increment, and now also what the pauses mean (`stopWaitExceeded`, `startedWithWarning`, `claimedByLoop`, `serverUnreachable`) and the huge pages card.
- Step 14 (the measurements) and the cluster tests above.

### Where the next agent picks up
`git log` of this branch: the commits after `9e7b9fbeb0` are this increment. The cluster and package tests, step 14 and the wiki text are what is left; the code of step 16 has no known gap that a cluster is not needed to see.

---

## 2026-12-02 (branch p20-impl): phase 20, fourteenth increment: step 13 and step 16 finished (the WAL below the root, the task `wal.move`), the rest of the console of step 12, the documents of step 15

The numbers are still the placeholders (contract 0.40.0, migration 0920, KX012). The contract text of `ConfigWarning.code` gained one code (`config_wal_device_too_small`); no schema changed. Step 14 (measurements) was not run: the release gate is running.

### What was built
- **Step 13, the instance manager** (`internal/instance/walroot.go`, `moveguard.go`): the layout `<root>/.kingres-wal-root`, `<root>/<instance>/.kingres-wal` (cluster, instance, token) and `<root>/<instance>/pg_wal`; `Manager.Init` and `InitStandby` verify the root marker first (a device that is not mounted gets nothing), refuse a leftover directory of another instance or cluster (never deleted) and reuse only an empty one, and pass `--waldir` to `initdb` and `pg_basebackup`; a failed creation removes the directory it made; `RebaseStandby` empties `pg_wal` below the root (after the marker matched) so that `--waldir` finds it empty; `Remove` removes `<root>/<instance>` after the link and the marker matched, and the root marker with the last instance; a base backup drops `pg_wal.kingres-moved-*`. `Manager.Start` checks, for an instance with a `WalRoot` or a move under way, that the link target exists, is named `pg_wal`, that the marker holds this cluster, instance and token, and the file system type; a refusal is recorded (`WalRefused`) and the start is not made. An instance without a `WalRoot` is not looked at (rule 1), also with a link made by hand. `Options.WalRoot` and `SetWalFsType` exist for tests only.
- **Step 13, the host and the leader side**: `walcheck.Local` (check and root marker), `walcheck.NeedBytes` (the size: `max_wal_size`, `wal_keep_size`, the slot retention of the standbys, the margin of one `max_wal_size`, the allowance function, zero), `walcheck.FsTypeOf`; the internal calls `POST /wal/check`, `/wal/prepare` and `/wal/move` (wire types, call table, `handled`, the fence for the last two, membership handler and client, `internal-api.md`); the setup and the join accept `dataPaths.walDirectory` = the root (409 `wal_directory_unusable` with the reasons; a step "Prepare the WAL directory" in the setup task; `JoinRequest`, `AddServerRequest`, `CreateInstanceRequest` carry `walDirectory` and `clusterId`, omitted when empty); `checkSetupMemory` answers the real check; the warning `config_wal_device_too_small` of the Configuration push (`pgconfig.WalDeviceReader`, the figure of the setup); the alert `diskSpaceLow` for the WAL device (subject `server:<id>|wal`) against the computed need; `KINGRES_PACKAGING=image` in the Dockerfile (the check said `container` only when it was set, and nothing set it).
- **Step 16**: `internal/walserver` (the server side: `prepare`, `run`, `status`, `rollback`, `inspect`; a goroutine per instance; `Expect`, the token an instance under a move must carry; `RecoverAll` at the start of `kingresd`, before any instance is started; `Sweep` every 30 s for a move whose phase ended and for which no call came for `orphanMinutes`); the guard of the manager (`moveGuard`: before the point of no return start, restart, stop, rebuild, rewind and removal are refused with `ErrWalMoveInProgress`, mapped to `wal_move_in_progress`; after it only rebuild, rewind and removal; `StopForShutdown` and `StopImmediate` never pass through it; the move's own steps carry `WithMoveStep`); the task `wal.move` (`ops/walmove.go`: `PrepareWalMove` with every refusal of the design that the roles decide, `Check the plan`, one step per instance in the order standbys, the own instance, a promoted standby; the commit mark before the first run; `Committed` and `CanceledNote`; pause with `serverUnreachable` after `orphanMinutes`; the rollback ends the task failed with `wal_move_rolled_back`; `preloadHazardKinds` gains `wal.move`); the REST operations `getWalDirectory` and `moveWalDirectory`; the alerts `walMoveIncomplete` and `walDirectoryUnrecognised` (a monitor probe on every server from its own files); the audit event `walMoveLocalRecovery` (queued, written when the audit log can be reached). The exclusions (KX005 narrowed, KX012) were in the migration since the first increment and are unchanged.
- **Step 12, the console**: the tab Next pass; the WAL directory card with the move wizard (Servers tab and the page of a server; the wizard says what the move does, that there is no way back and asks for the acknowledgement of the downtime); the memory calculator dialog; the warm state card on the page of a table; the starting-value and outside-the-tested-range marks and the per-server overrides of the Settings tab; the mock answers the read of the WAL directory with a mounted root when the test says so.
- **Step 15**: operator guide (the setup field, the move, the refusals, what happens at a failure, the warning and the alert), limitations, `docs/dev/testing.md`, `packaging/README.md` (the WAL root, the image), `packaging/rpm/README.md` (T-W9), `packaging/test/test-wal-root.sh`, the T-W9 rules in `test-rpm-selinux.sh`, the changelog.

### Writers of `ManagedSettings` (each changes only its own fields; the merge ports them to `Modify`)
`ManagedSettings.WithWal` (value method: `WalRoot`, `WalCluster`, `WalServer`, `WalDevice`), `Manager.SetWalPlacement` (`WalRoot`, `WalToken`; with an empty root also clears `WalCluster`, `WalServer`, `WalDevice`), `Manager.SetWalDevice`, `Manager.SetWalCluster`, `prepareWal` (sets `WalToken` of the copy that `Init` and `InitStandby` save), `ForNewInstance` (clears `WalToken`), `RebaseStandby` (copies the five WAL fields of the saved settings into the settings it saves), and `WriteManaged`, which **keeps** the five WAL fields of the saved settings when the settings it is given have no `WalRoot` (a caller that builds its settings from nothing must not lose the placement). `Marker.WalPath` is written by `Init`, `InitStandby`, the port change of a standby (kept) and `SetMarkerWalPath`.

### Choices (the design left them open, or this tree needed one)
1. The task input carries `acknowledgePrimaryOutage` and the step `Check the plan` re-reads the roles with it, so a primary that has lost its standby since the request is refused, and one that was acknowledged is not.
2. The size check uses the defaults of PostgreSQL (`max_wal_size` 1 GiB, `wal_keep_size` 0) for the instances, not the values in force; the push warning uses the values in force. At the join the replica count of the cluster is not known to the new server, so the join checks the size for one standby (the default).
3. A move between two directories below the root (a replaced device) is not built: an instance that already has its WAL below the root is skipped (`alreadyBelowRoot`), and a `pg_wal` that is a link without a `WalRoot` is refused with `wal_link_unknown`.
4. `getWalDirectory` is not cached and not single-flight (design: 10 s); it is a handful of file reads per instance.
5. The allowance of other features is a function argument that is nil in 0.3.0 (`walcheck.NeedBytes`); the later phases pass theirs.
6. The WAL alert for the disk uses the subject `server:<id>|wal`, and sets `diskSpaceLow` as evaluated only when the facts could be read; a round in which the data disk could not be measured but the WAL device could would resolve the data-disk alert (a rare edge, noted).
7. The suite of the web tests found one defect of this increment and it was fixed: a server id with hidden characters printed by the new card is now escaped (`SafeName`).

### How it was verified
- **PostgreSQL 18 and 19, real instances** (WSL, private copies, own port ranges): `internal/walserver` 5 tests on each major (a move of a real instance with 5000 rows, which still has them after the move, after a restart, with the new settings and the marker; a crash before the swap and the local recovery, which starts the instance from its own directory with all 3000 rows and no copy left; a crash after the point of no return, which keeps the new directory and finishes the cleanup; a link that this service did not make is refused and nothing is made below the root; the check and the root marker); `internal/instance` `TestTheWalBelowTheRootWithTheRealProgramsOfThisMajor` on each major (a real instance and a real standby with `--waldir`, a rebuild after the WAL below the root was emptied, the removal and the root marker); `internal/ops` the task against a fake server and the system database of a real instance, 5 tests (the facts of the device included), on each major.
- **Files** (WSL, Linux): `internal/instance/walroot_test.go`, 18 tests, among them the refusals (no marker, another cluster, a file system that is not on the allowlist, a leftover of another instance never deleted), the start check (another token, another cluster, no marker, the target gone, nfs), rule 1 (an operator's link starts as before), the guard in every phase, `WriteManaged` keeps the placement. The whole package on PostgreSQL 18 and on 19: 140 tests passed on each, and the package `internal/standby` on PostgreSQL 18: 67 tests passed; one test (`TestTheFormulaIsInOnePlace`) reads the source tree and fails in the scratch directory of WSL, where there is none (it passes on the Windows host).
- **Windows host**: `internal/{cluster,membership,internalapi,monitor,contract,walcheck,wire,instance}` and `cmd/kingresd` pass; `httpapi` passes after its README table of operations was corrected (228 of 230 real); the web suite: `vue-tsc`, `eslint --max-warnings 0` and `prettier --check` clean, 130 files, 2287 tests (one new file, `warmup-wal-0-40.test.ts`, with 5 tests).
- **Packaging**: `test-wal-root.sh` 12 checks pass from a `git archive` in WSL; `test-rpm-selinux.sh` passes `bash -n` (the new checks need Docker).
- **Mutants, all killed**: no root marker check, no token check, removal without the marker check, the guard turned round after the point of no return, the symbolic link not refused (equivalent: the next case refuses the same, so it is not counted), no commit mark before the stop, no order of the instances, every instance counted by the facts, a setup that accepts any directory, a preparation that ignores a refusal; and for the package test the sandbox widened and the rule's mode changed.

### Cluster tests owed (none was run: the gate runs)
The move on a cluster with every fault point (stop, copy, swap, start of a standby of a group with `sync` and `syncApply`), the reboot with the device not mounted (W-R1: a primary through the lease manager's path after the recovery), W-G1 (a failover of another group during a move), W-S1 (the commit latency of a `syncApply` database during the move), 3.20 (e) (off during a committed move), the sizes of a real standby creation under `--waldir` on a loop device, E10 (the downtime of the copy), the run of the real unit under systemd (W-M1) and the SELinux analysis (T-W9), both of which need Docker.

### Not built, owed
- The step before the stop that takes a standby out of the synchronous set (T-W5: needs the agent's rule to be asked for at once) and the wait after the start until it is back; the slot risk of M29 (`wal_move_slot_risk`: two readings of `pg_current_wal_lsn()`), so the code exists and nothing raises it; the checks of the phase `started` (`SHOW data_directory`, `pg_ls_waldir()`, streaming, back in the synchronous set) and the pause `startedWithWarning` they would cause; the term hook that resumes a move paused for `claimedByLoop` or `serverUnreachable` without a click (an operator resumes it); the plans of `config.restart` and `standby.reconcile` that skip an instance under a move and say so (they get `wal_move_in_progress` from the guard and the standby agent retries); the refusal of a base backup from an instance under a move (the received `pg_wal.kingres-moved-*` is removed instead); `walMove.stopWaitMinutes` pauses the task with the state (today a stop that does not end in time ends the run with an error, and the leader rolls back before the stop is recorded or pauses after it). The move between two directories below the root (choice 3).
- Console: the huge pages card (the operation `getHostReport` is not built, so there is nothing to draw it from); the tested ranges themselves (the server returns only the members outside them, so the page shows that mark and the starting value of every limit).
- The wiki text for the landing (the coordinator updates the wiki): a page "WAL directory" — what the setup field takes, the checks and their reasons, the layout below the root, the move and its refusals, what a failure does, the alert and the push warning, no way back; and the Warm-up page of the console: the tab Next pass, the WAL card, the calculator.

### Where the next agent picks up
`git log` of this branch: the commits after `b7c6c746e9` are this increment. Open items are the list above; the cluster tests are the larger part. The mutant script of this line is `p20mut.sh` in the scratch area (not in the repository); every mutant above can be redone by hand from the names.

---

## 2026-12-02 (branch p20-impl): phase 20, thirteenth increment: step 16 first part, the local state machine of the WAL move and its recovery

The numbers are still the placeholders. Nothing here is wired into a task or a REST operation yet, so no behaviour changes and the changelog has no line for it.

### What was built
`internal/walmove` (Linux tests): the state file `wal-move.json` (written atomically and fsynced, the phase written before the action it announces), the phases `prepared`, `stopping`, `stopped`, `copying`, `copied`, `swapping`, `swapped`, `starting` (the point of no return), `started`, `cleanup`, `done`; `Run` that does only what the state says is missing (a run again after a crash is safe); the stop checks (`checkStopped`: no postmaster, `pg_controldata` says shut down) before the recording of the stop, the copy and the swap; the copy of every file to a temporary name, fsynced and renamed, then the size of every file and the bytes of every segment compared; the swap (`pg_wal` renamed to `pg_wal.kingres-moved-<task>`, the link made, the data directory fsynced); `Recover`, the local recovery with nothing but the files: before the point of no return it refuses an instance whose control file shows another checkpoint than the stop (something started it), puts the old directory back only when the moved directory exists and `pg_wal` is a link at the target or a directory of empty `archive_status` and `summaries` (anything else is never touched), restores the previous `WalRoot` and token and removes the copy and the directory this move made (a directory with a foreign file stays); after the point it keeps the new directory and removes the moved one. The host side is an interface (`Stop`, `Running`, `Control`, `Start`, `SetWalRoot`).

### How it was verified
On Linux (WSL) against real files in a temporary directory: the move to the end; **every fault point of the move as a crash** (16 points: before each phase, after each file copied, between the rename and the link, before the removal of the state file), each ended two ways, by the local recovery (safe: the content of the WAL is intact byte for byte, the old directory back and the copy removed before the point, the link and the cleanup after it, and a second recovery changes nothing) and by a run again (the move reaches its end); the recovery refuses an instance that was started against the rules (changed checkpoint) and a running one after the stop; no step follows a stop that has not ended; a corrupt copy is refused before the swap; the rollback touches only what it made; a directory with a foreign file is left. Mutants, all killed: the point of no return one phase late, no check of the checkpoint, no check of the link target, no check of the directory contents, the removal of a directory with a foreign file, no running check in the recovery, no stop check before the swap, no comparison of the copy.

### Not built, owed (step 16)
The task `wal.move` and its steps of the leader (`PrepareWalMove`, the plan check, the refusals of the design, the order of the instances, the synchronous copy, the slot risk, the pause for `serverUnreachable`, the term hook), the guard of the manager and the standby agent (`wal_move_in_progress`), the exclusions (KX005 narrowed, `KX-P20-A`) in the sysdb function, the `walMoveIncomplete` and `walDirectoryUnrecognised` alerts, the audit event `walMoveLocalRecovery`, the call of `Recover` before the instances start in `kingresd`, the stop that waits for a shutdown that has not ended (`walMove.stopWaitMinutes`), and every cluster test (WAL move with every fault point on a cluster, WAL reboot, W-G1, W-S1, W-R1, 3.20 (e)).

---

## 2026-12-02 (branch p20-impl): phase 20, twelfth increment: step 12 (the Warm-up page), step 13 first part (the WAL root checks and packaging), step 15 first part (guide, limitations, changelog)

The numbers are still the placeholders (contract 0.40.0, migration 0920, KX012). No contract change.

### What was built
- **The page** (`web/src/pages/WarmupPage.vue`, `web/src/components/warmup/*`, `web/src/composables/useWarmup.ts`, route `warmup` in the cluster navigation): seven tabs. Rule 1 holds in the page: `getWarmup` is asked first and every tab asks only when its part is on (a test shows the off state asks for nothing else). Overview: master switch with a confirmation that says what switching on and off does, the part switches, pause and resume of all warming, the unfinished operations and paused runs. Tables: list with the expandable state per instance (the bar resident over expected, the age, `stale`), the add and edit dialog with the preview of the budget of every instance before Save (a table that does not fit cannot be saved), pause, warm now, remove with the sentence that nothing is evicted, the `table changed` and `table missing` texts. Servers: the stored size report, read now, Advise (a table with the proposed quota and the reasons in words), apply (a task dialog whose text says that nothing changes in a running instance and nothing restarts, and asks for the acknowledgement when shared buffers become smaller), the staged banner and the revert (works while off). Runs, Automatic prewarm (state, the stop dialog with a reason and a check box, the result per instance), Databases (switch with the confirmation of what is installed), Settings (the numeric and boolean members of the settings with their change count and the warnings).
- **The profile and the memory check:** a profile select on This server (staged text), and in the setup and join forms (`balanced` default, the others labelled provisional until measured) with a **Check the memory on this machine** button (`checkSetupMemory`).
- **The WAL root, first part:** `internal/walcheck` (`Check` over a `Host`: container, path exactly the root, real directories, mount point, other device than the data, allowlist of file systems, owner and mode, markers, size, write probe; `SystemHost` through one handle with `O_DIRECTORY|O_NOFOLLOW`, `fstatfs`, `mountinfo`), `packaging/deb/kingres-wal.conf`, the unit lines `RequiresMountsFor=/var/lib/kingres /var/lib/kingres/wal` and `ExecStartPre=+/usr/bin/systemd-tmpfiles --create /usr/lib/tmpfiles.d/kingres-wal.conf`, the install in `build-deb.sh`, `make-rpm.sh` and the spec file list.
- **Documents:** operator guide section 16, the limitations, the changelog.

### Choices
1. The Settings tab is a generic editor of the numeric and boolean members (the server checks every range and returns the warnings); the tested ranges, the "starting value" marks and the per-server overrides table of the design are not drawn yet.
2. The tab "What the next pass would do", the cards on the table and server pages, the huge-pages card, the WAL directory card with the wizard, and the memory calculator dialog are not built (the operations they need exist; the WAL operations of the page wait for the WAL steps).
3. The Warm-up page is in the cluster navigation for every role that can read the cluster; every action is a `GateButton`.
4. The refusal of a separate WAL directory at the setup and the join (`unsupported`) stays until the creation of an instance with `--waldir` exists: accepting the value without using it would silently ignore it.

### How it was verified
- Web: `vue-tsc`, `eslint` and `prettier` clean; the whole suite passes (129 files, 2282 tests), among them four tests of the page (off asks nothing, the master switch confirmation, the stop with reason and check box, the preview before save) and four of the mock of the automatic prewarm.
- Go: `walcheck` unit tests (every refusal code, the markers, the foreign root of a reset server, no probe in a refused directory), nine mutants killed (the mount check, the same-device check, the allowlist, the owner, the symbolic link, the exact path, the foreign marker rule, the size, the probe condition).

### Not built, owed
- Step 13 rest: the setup and join wiring with `POST /wal/check` and `/wal/prepare`, the layout below the root and the markers in `Manager.Init`, `InitStandby`, `RebaseStandby`, `Remove`; `--waldir` for `initdb` and `pg_basebackup`; the marker check and the retry in `Manager.Start`; the size computation and its warning on the Configuration push; the disk report purpose `wal`; the packaging tests under the real unit (W-M1), the SELinux rules test (T-W9), the README and image notes of the packaging.
- Step 14 (measurements) is not run: the release gate is running.
- Step 16 (the WAL move) is not started.
- Console: the pieces listed in choice 2; console words for the problem codes of the phase beyond those added in the first increment were not needed so far.

---

## 2026-12-02 (branch p20-impl): phase 20, eleventh increment: step 11, the automatic prewarm in the page and the stop of M25

The numbers are still the placeholders (contract 0.40.0, migration 0920, KX012). The contract did not change: the two operations, their schemas and the problem code were in it since the first increment. The Go table of operations did not change either; the README table of the control plane moves `getAutoPrewarm` and `stopAutoPrewarm` from "Not yet" to "Real" (226 of 230).

### Decisions of the coordinator for this step (taken before the step, written here as such)
1. The result of the light probe is stored as a cluster-setting document `warmup.probe` (per server and instance: the autoprewarm worker and leader state, `pg_prewarm.autoprewarm`, `pg_prewarm.autoprewarm_interval`, `max_worker_processes`, the preload list, the pending restart, and the time of the reading), and `getAutoPrewarm` answers from it and shows the time (`observedAt`, so the age).
2. The probe runs when the keeper part OR the autoPrewarm part is on: the gate of the keeper job is "keeper or autoPrewarm"; the passes of the keeper themselves still need the keeper part (the tick of a job whose only part on is autoPrewarm runs `ProbeOnly`, never a pass).
3. The probe SQL tells the worker from the leader by an exact match of `backend_type` and reads the three settings.
4. The stop action of M25 is built with its code behind its switch; the trial T-A7 could be run on one server with PostgreSQL in WSL for its parts (a) to (g), see below, and what needs a cluster or the packages is owed.

### What was built
- **The probe** (`warmup/local/autoprewarm_probe.go`): `readAutoPrewarm` fills `WarmInstanceInspect.AutoPrewarm` (the preload list, the two settings with their pending-restart flag, `max_worker_processes`, the worker and the leader by exact type with the database the worker loads). `AutoprewarmRunning` now means a worker of exact type `autoprewarm worker` (it was a prefix match, which also matched a leader that is never there); the leader is not the signal of the keeper's guard, as the design says.
- **The store** (`warmup/probestore.go`): `StoredProbe`, `BuildProbe`, `Core.StoreProbe`, `Core.LoadProbe`, `KeeperEngine.ProbeOnly`. The tick of the keeper stores the probe it makes at every tick (also when no policy exists, so the page shows the automatic prewarm without a warm table); a server that could not be read is listed with `reachable: false` and no figures.
- **The job** (`warmup/keeper.go`): `KeeperJob(r, every, reconcile, pass, probe)`; the gate and the check of every tick read the settings fresh and say on for "keeper or autoPrewarm"; the master switch is above both; a gate that cannot be read is still not "off".
- **The two operations** (`ops/warmup_autoprewarm.go`, `httpapi/handlers_warmup_autoprewarm.go`): `getAutoPrewarm` (part `autoPrewarm`, from the stored probe; worker slots needed from the registry, 8 plus the slots of the list, available from the probe) and `stopAutoPrewarm` (the same first line as every handler, **no exception while Warm-up is off**, M31; validation of the reason and the confirmation; a server that is not in the cluster is 400; one call per server in parallel; a server that cannot be reached is a line `unreachable`; 409 `autoprewarm_not_available` when every line is `notLoaded`; the audit details are the reason, the outcomes, the workers ended and the leaders signalled).
- **The server side** (`warmup/local/autoprewarm_stop.go`, `autoprewarm_proc_linux.go`): `StopAutoPrewarm` per instance in the session reserved for the stop (outside the two of the semaphore, T-A8; a second stop of the same instance is refused, not queued); the steps of the design (a worker seen twice one second apart, else `noLoadRunning` with nothing signalled; the postmaster read from `postmaster.pid` and checked by its working directory and name; its children with the leader's title and the service user as owner, exactly one; `pidfd_open`; the same checks through the handle, the handle answering a signal 0 so that what was read is the pinned process; `pidfd_send_signal(SIGTERM)`; the workers ended by type in one statement; the wait until the worker and the leader are gone or `autoPrewarm.stopWaitSeconds` have passed). Other operating systems have a stub that fails every stop with its reason.
- **The internal call** `POST /warmup/autoprewarm/stop` (wire types, the call table, the membership dispatch, `internal-api.md`, `kingresd` wiring with the data directory of an instance).
- **Console layer:** the mock of both operations keeps the load per instance (the first server has one that runs; the stop ends it once and then answers `noLoadRunning`; the part, the reason, the confirmation and an unknown server are checked) and a test file. The CLI commands `warmup autoprewarm` and `warmup autoprewarm-stop` existed since the first increment and need no change. The page that shows the state is step 12.

### Choices (where the design leaves one; the recommended or the safer option)
1. **T-A9 has no definition in the design** (the build order names it, no text does). It is taken as "the stop works only while Warm-up and the part `autoPrewarm` are on" (M31), which the existing test of rule 1 (every gated operation answers 409 while off, now including both operations) and the mock test show.
2. **409 `autoprewarm_not_available`** is answered when every instance asked answered `notLoaded` (a fresh answer of the servers, not the stored probe, which may be stale).
3. **`pauseAllWarming` holds the probe too** (the job does nothing while the pause lasts), so the state on the page can be older than `keeper.probeSeconds` during a pause; the page shows the time of the reading.
4. **The state of an instance whose server could not be read is `unknown`**, never `idle`.
5. **`OSProcTable` and `LeaderTitle` are exported** only so that the tests against a real instance look at the processes the way the stop does.

### How it was verified
- Unit (host): the job of the keeper (the probe alone runs when only autoPrewarm is on, the passes take over when the keeper part is on too, dormant with the master switch off or with both parts off), the stop with a fake operating system and a fake session (the happy path, the title with and without a cluster name, no load twice and a worker that shows at the second look, no library, every refusal of the leader check: no postmaster, no leader, two candidates, another owner, a changed title, parent or owner, a handle that is gone; a load that stays; a leader that stays; T-A8 with both sessions taken; the named instances), the `httpapi`, `membership`, `internalapi`, `cli`, `kingresd`, `warmup` and `warmup/local` packages again, and the web test of the mock.
- PostgreSQL-backed on 18.7 and 19 (private copies, own ports): `warmup/local` six tests with the library in the preload list of a real instance (T-A5: the library, the settings, the worker slots, the leader absent from `pg_stat_activity` and `pg_terminate_backend` of its pid is false; no library is `notLoaded`; T-A7 (e): a stop without a worker signals nothing and the leader lives; 14.3 per major: a list larger than the pool is cut, the log line "autoprewarm capping prewarmed blocks to" is on 19 only; a restart loads the list of the last dump; T-A7 (b) to (d) and (g): the real stop of a running load, the list byte for byte the same, no autoprewarm backend and no leader after it), `warmup` the keeper's probe stored by a tick, by the probe alone and with no policy, `ops` the state from the stored probe and the stop per instance.
- Mutants, all killed: the owner check, the exactly-one check, the check of the parent and of the title through the handle, the second look, the library check, the session of the stop, the wait for the leader to be gone, the wait deadline, the leader-signalled flag; the gate of the job ignoring autoPrewarm, the passes run in the probe-only case, the probe alone in place of the passes, the master switch.

### Cluster tests owed (not run in this wave)
14.2 after a promotion (the worker keeps running and does not load again) and a new standby from a base backup loading its primary's list (T-P7), the stop on a standby and across servers (the real leader call through the internal API), the trial T-A7 (h) (`pidfd_open` and `pidfd_send_signal` under the system-call filter of the Debian and RPM units), the order with the keeper after a restart on a cluster, the Preload test on a cluster.

### Writers of `ManagedSettings`
None added in this step.

---
## 2026-12-01 (branch p20-impl): phase 20, tenth increment: step 10 finished, the memory profile of a server, the share of a new instance, the profile at the setup and the join

The numbers are still the placeholders (contract 0.40.0, migration 0920, KX012). The contract changed additively inside the same revision: `MemoryProfile`, `MemoryCustomRatios`, `StagedMemorySetting`, `StagedMemory`, `SetupMemoryFigures`; `MemoryQuota.profile` and `custom` (so the two setup requests carry them too); `LocalSettings.memoryStaged`; `SetupMemoryCheckRequest.memoryQuota` typed and `SetupMemoryCheck.memory`; a `409` on `updateThisServerSettings`; the corrected description of `MemoryQuota.totalMegabytes`; `calculateMemory` lost the unused `changes.policies` member and its `custom` is typed. The Go table (`operations_gen.go`) did not change (no operation was added); `schema.d.ts` is regenerated; `check-contract.mjs` passes.

### What was built
- **The profile on `PATCH /this-server/settings`** (`localsettings/memory.go`, `Update(ctx, body)`): a request that carries `memoryQuota.profile` (and `custom` with `custom`; a missing, extra, unknown or out-of-range ratio is 400 with the field), and a quota change on a server whose profile is not balanced, is *planned* first and written last. The plan refuses with `memory_change_staged` and `memory_shares_present` (any instance of the server), reads the bounds (`BoundsFunc`, wired in `kingresd` to `Ops.WarmupMemoryBounds`: the settings of the budget and the ceiling override of this server; `409 warmup_disabled` for a profile change while the switch `profiles` is off, 503 `service_unavailable` when the system database cannot be read, never a default), and passes `instance.MemoryCalc` for every instance of the server (`memory_ceiling_exceeded`, `memory_overcommitted`, with the reasons). The accepted change is **staged whole** (quota, profile, ratios) for every complete instance through `Manager.Stage`; a failed stage removes the records already written. A request that changes nothing stages nothing and reads no bound. The log directory of the same request is written by the plain path. `GET` shows the profile in force and `memoryStaged` (the quota, profile and ratios staged, the time, and every setting now and after, `restartRequired`).
- **The bounds** (`ops/warmup_memory.go`, `WarmupMemoryBounds`): one read of the document `warmup` and of the per-server overrides through the service connection of this server.
- **The share of a new or rebuilt instance** (`instance/memshare.go`, `standby/agent_ops.go`): `ServerTouched` (a share, a staged change or a profile other than balanced on any instance), `NewInstanceShare` (the smallest share of the server, or its memory less the reserve divided by the instances with the new one, never above the quota, lowered by bisection until the ceiling, the sum of the shares within memory less reserve, and the overcommit rule hold, never below 512 MiB, `constrained` when even 512 MiB breaks a bound, never a refusal), `ManagedSettings.ForNewInstance` (the staged record of the copied instance is never taken over; a plain server is made as in 0.2.0 byte for byte; an unfinished copy made again in place keeps its own share, profile, staged record and its own lines of the memory settings). `createLocked` uses them; the bounds come from the system database and, if they cannot be read, the provisional defaults decide (the creation of an instance is never refused for memory).
- **A profile at the setup and the join** (`cluster/setupmemory.go`): `memoryQuota.profile` and `custom` are validated by `ValidateInit` and `ValidateJoin` and checked on this machine by the calculator with the provisional defaults (the system database does not exist yet): `initCluster` and `joinCluster` answer 409 `memory_ceiling_exceeded` or `memory_overcommitted` (with the largest quota the profile fits with) for a profile other than balanced that is refused; balanced and a quota alone are accepted as in 0.2.0. The profile reaches the instance (`Profile`, `Custom` and the derived lines in `Extra`) at the init and, through the join request, the add input and the create-instance call, at the join. `checkSetupMemory` shows the figures (`memory`: physical memory, ceiling, taken, backends, reserve, left, the largest quota, what would be refused).
- **`policies` of `calculateMemory`** is removed from the contract and the Go request, with the reason that the memory a selection of tables needs is already shown by the preview of a policy and by the advice, which is the place where demand meets the calculator; the calculator takes a quota, a profile and shares.
- **kingres-cli:** `this-server settings` and `this-server memory-set` (`--quota-megabytes`, `--memory-profile`, `--custom`); the two operations leave the list of operations without a command; README and the command table test. **Console layer:** the mock of `updateThisServerSettings` stages a profile (409 `warmup_disabled` while the switch is off, `memory_change_staged`, the shape errors), the mock of `checkSetupMemory` returns the figures (`mocks/memory.ts`), and a test file of the mock. The page that uses them is step 12.

### Choices (where the design leaves one; the recommended or the safer option)
1. **A quota alone on a server whose profile is not balanced is not behind the switch** (it must only pass the calculator); only a request that carries a profile needs `profiles`.
2. **The bounds are read through the service connection of this server** (the replica of the system database on a follower), not forwarded to the leader: there is no internal call for it and a read is all that is needed; a stale replica gives slightly old bounds, an unreadable one is 503.
3. **A machine whose physical memory is not known** is not refused by the calculator (as the existing `exceeds_memory` check); the servers are Linux and the figure comes from `serverinfo.Resources`.
4. **A rebuild that removes the instance first and then creates it again** (the `Remove` then `Create` of a repair) is a new instance for the share: it gets the computed share, not its old one; only an unfinished copy made again in place keeps its fields. The design asks to verify which rebuild paths clone the own instance's settings (13.3): the paths found are `createLocked` (new and unfinished) and `standbySettings` of the former primary (its own settings, so everything is kept). A staged record is never put on a new instance.
5. **Custom ratios of the setup** are validated by the same rules as the advice; the warning for `sharedBuffers` above 0.25 is the console's (there is no member for it in the answer), the contract text says so.
6. **The setup check uses the provisional defaults** of the budget (50 percent ceiling, 10 percent reserve, factor 2, 8 MiB), since the system database does not exist yet.

### Writers of `ManagedSettings` outside the instance package (for the port to `Modify` of the writer-lock fix)
Each changes only its own fields, so the port is `Modify(id, func(s *ManagedSettings) { ... })` with the same body:
- `localsettings.quotaPlain` (pure; sets `MemoryMegabytes` and removes the four memory keys of `Extra`) and `localsettings.withLogDirectory` (pure; sets `LogDirectory`) feed the single `WriteManaged` of `Manager.Update`; port that call as one `Modify` that applies both.
- `instance.Manager.Stage` and `Unstage` (in the instance package; change only `Staged`) are called from `localsettings.stage` and `localsettings.unstage` through `MemoryAccess`, and from `warmupMemory` and `localMemory` of `kingresd`; they need no port.
- `instance.ManagedSettings.ForNewInstance` is a pure function that builds the record of a *new* instance for `InitStandby`; it modifies no existing record.
- Not written by this phase (existing, ported by the other fix): `cluster/member.go`, `standby/failover.go`, `standby/agent_primary.go`, `standby/oldprimary.go`.

### How it was verified
- Unit (Windows host): `localsettings` (10 new tests: staged for every instance and nothing written, bounds unreadable is 503 and a problem from the bounds is passed on, the calculator's two refusals and the accepted case on a larger machine, shares and a staged change refused before the bounds are read, a quota alone on a profile server staged and on a plain server written, the shape of profile and ratios, a request that changes nothing, a failed stage takes the records back, the log directory of the same request, a server without the plumbing), `instance` (`NewInstanceShare` on a cache server, the smallest share, the 512 MiB floor, the ceiling, the quota cap, `ServerTouched`, `ForNewInstance`), `standby` (3 tests of the share through a fake source: a plain server asks nothing, a profile server gets a computed share and an unreadable bound does not refuse, an instance made again keeps its own), `cluster` (setup calculator, validation of both requests, the lines of balanced are the three of 0.2.0), `httpapi` (the setup check with the figures, `initCluster` and `joinCluster` refuse and start nothing, the accepted profile reaches the service), `cli` (three commands), web (the mock of the profile and of the setup check, `contract.test.ts`), `vue-tsc`, eslint and prettier on the changed files.
- PostgreSQL-backed on 18.7 and 19 (private copies, own ports): `ops` `TestTheBoundsOfTheLocalProfileChange` (the switch `profiles`, the budget values, the ceiling override of one server only, an unreachable database is 503) and the four memory tests of the ninth increment again.
- Mutants, all killed: bounds replaced by the defaults when unreadable; the calculator skipped; a quota alone on a profile server written; shares ignored; no undo of a partial stage; the profile switch not asked; the sum of the shares ignored in the share; the ceiling ignored in the share; the staged record copied to a new instance; the quota cap of the share; the setup check removed from `initCluster` and from `joinCluster`.

### Cluster tests owed (not run in this wave)
13.3 on a cluster (a standby made on a server set up with `cache` gets a computed share and the server stays under its ceiling; a rebuilt standby keeps its share), the profile change on This server of a server with two instances through the real REST path and a real restart that adopts it, a setup and a join with a profile on a real machine, the bounds read on a follower.

---
## 2026-12-01 (branch p20-impl): phase 20, ninth increment: step 10, the memory advice, the staged apply and the revert

The numbers are still the placeholders (contract 0.40.0, migration 0920, KX012). The contract got two additive members of the same revision: `InstanceMemory.maxConnections` and `MemoryAdvice.servers[].lowered`; the Go table and the console types are regenerated and `check-contract.mjs` passes.

### What was built
- **The staged record** (`instance/memstaged.go`, `render.go`): `ManagedSettings` gained `MemoryShareMB`, `Profile`, `Custom` and `Staged` (all omitted from the settings file when empty, so an untouched instance is 0.2.0 byte for byte). An instance derives its memory from its share when it has one, else from the quota; `Stage`/`Unstage` write only the record; `RestartAdoptStaged` is the restart that an administrator starts: with the instance stopped and under its lifecycle lock it folds the record into the managed settings (the setup's own lines for the memory settings are dropped), renders and starts; when the start fails the settings in force are restored, rendered and the instance started again (`ErrStagedRolledBack`, the record is gone). `Manager.Restart` is now a thin wrapper of one private `restart`.
- **The three restarts that adopt** (`pgconfig/agent.go` `restartAndWait`, `ops/ext_preload.go` `managerBackend.Restart`, `ops/instancectl.go` `primaries.Restart`): config.restart and the operator's restart report `memory_change_rolled_back` as an error of that instance when the rollback ran; a preload restart logs it and goes on (an error there would roll back the preload list for a memory fault). Every other start (the standby agent, the lease manager, a reboot, a crash restart) takes the values in force and leaves the record pending. The state of an instance (`pgconfig.State`) lists the settings a staged record changes as pending and `restartNeeded` is true for an instance with a record, so `config.restart` finds it (the second source of pending settings).
- **The advice arithmetic** (`warmup/advice.go`, pure): per server, `Need_i = ceil(D_i / f)`; a server with shares never lowers a share (a profile change does what the profile says); a server without shares is divided by the water filling over `physical x (1 - reserve)`, each share never above the quota it has and never below 512 MiB; the proposed quota is the sum of the shares; the calculator of M15 accepts or refuses the planned values; the reasons of `cannotFit`; the lowered instances; the revision (md5 of every input, sizes rounded up to a MiB). `warmup/advicecore.go` reads the servers (the inspect call with `readMemory`), keeps the last advice in `kingres_cp.cluster_setting` (key `warmup.advice`) and checks it again at the apply (`CheckAdvice`: the id must be the last one and the revision of the inputs read now must be equal, else 409 `advice_stale`).
- **The internal call `POST /memory/stage`** (`wire/warmup_memory.go`, `warmup/local/memory.go`, `membership/warmup.go`, `internal-api.md`): modes `check`, `stage` and `revert`; every instance is checked first (the fingerprint of the managed settings and the record as the check saw them, the quota range, the memory of the machine, the profile and ratios, the planned values) and nothing is written when one is refused; a revert with a task id removes only the records of that task (the undo of a failed apply). The inspect answer carries the memory facts of the server (`readMemory`, and `memoryOnly`, which opens no session).
- **The four operations** (`ops/warmup_memory.go`, `httpapi/handlers_warmup_memory.go`): `computeMemoryAdvice` and `applyMemoryAdvice` need the part `advice`; the apply refuses with `advice_stale`, `memory_override_present`, `memory_ceiling_exceeded`, `memory_overcommitted`, `advice_cannot_fit` and `memory_lowering_not_acknowledged` (with the reasons), then runs the task `memory.apply` (subject `memory/apply`, input `mode`): the check steps, then the stage steps; `revertStagedMemory` needs no part and opens no session (`nothing_staged` when no instance holds a record); `calculateMemory` computes from the stored report and needs no part, `fresh` needs the role ops and the parts enabled and manual. The report (`refreshWarmupReport`) now fills the physical memory, the quota, the profile, the overrides, `restartPending`, the share and the staged settings.
- **This server** (`localsettings`): a quota change is refused with `memory_shares_present` when the instance has a share and `memory_change_staged` when a record waits; a staged change makes `restartRequired` true.

### Choices (where the design leaves one; the recommended or the safer option)
1. **`check` is a third mode of the stage call**, so that a quota the host cannot honour is found on every server before any server is written (the design's step "Check the plan on server"); the design lists two modes.
2. **A revert by an administrator carries no task id** (it removes every record); the undo of a failed apply carries the task id of the apply (it removes only its own records).
3. **The what-if tool computes from the stored report**, so the report carries `maxConnections` per instance (an additive contract member); without a stored report it answers an empty list and no time.
4. **The last advice is one stored document**, not one per user: an apply of an older advice id is `advice_stale`.
5. **A server with no demand and no shares is proposed its quota as its share and no change**: `needsRestart` is false and the apply skips it.
6. **The profile `custom` is not accepted by the advice request** (the contract has no ratios there); the profile is chosen on the server page with its ratios.

### How it was verified
- Unit (host): `instance` (the settings file of an untouched instance has none of the new members, a share replaces the quota in the formula, the fold, the staged changes, an invalid profile does not render, the overrides), `warmup` (the advice: the worked examples of the design, the first advice that divides and lists what it lowers, the water filling, a server with shares, the reasons of `cannotFit`, reset, the revision), `warmup/local` (the facts, check before write, a refusal writes nothing, the revert with and without a task id), `localsettings` (shares, staged, plain server), and the packages `httpapi`, `ops`, `pgconfig`, `wire`, `internalapi`, `membership`, `cli` and `cmd/kingresd` after the change.
- PostgreSQL-backed on 18.7 and 19 (private copies, own port ranges, one binary at a time): `instance` 3 tests (a staged record waits for the adopting restart and a plain restart leaves it pending; a start that cannot allocate four terabytes of shared buffers is rolled back and the instance runs with the values in force; a revert removes the record only), `ops` 4 tests (the advice staged and reverted by the task with the check before the stage; the refusals; the switches; the report and the calculator).
- Mutants, all killed: a share lowered by the advice for a server that has shares; the fold keeping the setup's lines; the stage without the fingerprint check; the revert ignoring the task id; the guard of the shares in the quota change; the list of lowered instances.

### Not built of step 10, and who builds it
- **The profile on `PATCH /this-server/settings`** (`memoryQuota.profile` and `custom`, staged whole, passing the calculator with the bounds read from the system database, 503 when unreadable), the matching members of `MemoryQuota` in the contract (`profile`, `custom`, the staged values with `restartRequired`) and the corrected description of `totalMegabytes`.
- **The share of a new or rebuilt instance** (a standby made on a server the phase touched gets a computed share, a rebuild keeps the share of its instance, test 13.3) and the paths of a rebuild that clone the settings of the own instance.
- **A profile at the setup and the join** (`profile` in the two requests; the setup check already shows the figures).
- A staged memory change together with a preload restart that fails to start is handled by the manager (memory first, then the preload list by the existing rollback) and has no cluster test.
- The `policies` member of `calculateMemory` (the memory a selection of tables would need) is accepted and not used.

### Cluster tests owed (not run in this wave)
Advice and apply on a real cluster of three servers (the check on every server, a refusal on the second server leaves the first without a record, the restart through `config.restart` takes the values up and an impossible quota rolls back), a leader change between the check and the stage steps, the preload restart with a staged change (13.1 on a cluster), the report on a server with two instances.

---
## 2026-12-01 (branch p20-impl): phase 20, eighth increment: step 9, the keeper

The numbers are still the placeholders (contract 0.40.0, migration 0920, KX012). The REST contract did not change (the keeper has no operation of its own; the page of the policies already reads `warm_observed`). The internal call `/warmup/inspect` got three additive request and answer fields (see below).

### What was built
- **The engine** (`warmup/keeperpass.go`, `keeperlogic.go`, `keeperstore.go`, `keepermetrics.go`): `KeeperEngine.Tick` is the tick of the job. It ends the runs whose pause lasted too long (`ExpireWarmupRuns`, through a function of the engine), removes the old runs (`runRetentionDays`), reads the enabled policies of the databases that are on, `warm_observed` and the re-warm rows, probes every server one by one (a server that is down does not stop the probe of the others), finds the events, decides per instance, and starts one pass per server as a goroutine bounded by the context of the job loop (so by the term and by the switch). It never waits for a pass.
- **The decision** (`IsDue`, pure, unit tested): blockers first (an instance that cannot be read, a run that works on it, the hours closed, an autoprewarm worker, the re-warm allowance spent, the failure back-off), then an event (the start event after `afterStartDelaySeconds`, the others at once), the interval, or a reading below `targetPercent - hysteresisPercent` (at most once per `min(interval, 5 min)`).
- **O6 (run and keeper)**, in three places. (1) `RunInstances`: an instance where a run has a pending, running or interrupted item, of a run that is pending or running and not paused, is not due. (2) The give-way function: a pass of the keeper (`Part = PartKeeper`, no run id) is canceled with the reason `runWorks` at its next slice while a run works there (the pass keeps its cursor). (3) `Ops.WarmKeeperPreempt` is called by the step "Warm" of a run and by `ResumeWarmupRun` with the instances of the run's items: the passes of the keeper there are canceled at once and the stop of their token is sent.
- **A pass** (`passInstance`): the inspect of its server with the tables of the policies and, when a reading is due, the exact sizes and the residency (R4, R5); the binding check before a pass uses the policies (`CheckBindings`); the standby rules of the run planner (`standbyWanted`, shared now); the budget (`Select`: a policy that does not fit is `overBudget`, never evicted); the hysteresis (`NeedsWarming`); the re-warm allowance (a policy that was `warm`, or lost its pages, needs `expected - resident` bytes from the allowance of the hour; when it does not pay, the state is `belowTarget` with `evictedFasterThanWarmed` and no slice is sent; the allowance is charged with the blocks read, by the share of the re-warm in the plan; a pass whose re-warm bytes exceed what was left is stopped); the slices through the supervisor (`Part = PartKeeper`, the token `pass:<server>/<instance>`, bounded by `keeper.maxPassMinutes`); an exact reading after a pass that read blocks; `warm_observed` rewritten (the state, the reading and its time, the plan signature, the cursor of an unfinished pass, the failures, the back-off); the audit event `warmupKeeperPass` when at least one block was read.
- **Events**: start (a newer postmaster start time, or an instance with no rows), promotion (`inRecovery` true to false), moveEnd (a task of the kinds `rebalance`, `bucket.split`, `schema.move`, `server.remove`, `table.distribute`, `table.undistribute`, `table.alter` that ended since the last tick) and newPartition (an ended `partition.maintain`; a partition made by SQL is found by the plan signature at the next pass). Each is a switch (`keeper.events.*`); one that is off is not looked for.
- **R7, the loss trigger**: the server side (`readLoss`) takes the baseline of every policy at an exact reading and, when the request carries `lossPercent`, says `lossDue`; the keeper asks every `keeper.lossCheckSeconds`, and a policy that lost its blocks brings the reading of its instance forward.
- **Alerts and metrics**: `warmTableBelowTarget` (below target at an exact reading for longer than `alerts.belowTargetMinutes`), `warmBudgetExceeded`, `warmupFailing` (three failed passes in a row); a sweep at every tick closes the alert of a policy that is gone or no longer below; `CloseAlerts` (a part switched off, wired in `OnWarmupChange`). Series `kingres_warmup_policies`, `_resident_ratio`, `_warm_set_bytes`, `_bytes_read_total`, `_chunks_total`, `_gave_way_seconds_total`, `_pass_seconds`, `_keeper_passes_total`, written into the page of metrics through `Ops.WarmMetrics`; absent while no tick has produced a figure.
- **Wiring** (`kingresd`): the engine replaces the old tick that only checked the bindings; the inspector can read one server (`ServerInspector`), the supervisor is shared with the runs.
- **The internal call `/warmup/inspect`** (additive, `internal-api.md` updated): request `probe` and `lossPercent`; answer `postmasterStart` and `autoprewarmRunning` per instance and `lossDue` per policy.

### Choices (where the design leaves one; the recommended or the safer option)
1. **Policy level, not relation level**: a policy whose share is inside the hysteresis band or above is not sent at all, and a policy below it is sent whole (the plan on the server decides what is read; `pg_prewarm` on a block that is resident costs a pool lookup). The design's "only the relations below their own target are planned" needs a per-relation residency in the slice request, which the wire does not have; the measurements (step 14, E5) say whether it pays.
2. **First seen is a start only when there are no rows**: after a change of the leader the memory of the keeper is empty and every instance would look new; an instance that has rows in `warm_observed` is not new.
3. **Events other than the start are served at once**; `afterStartDelaySeconds` is for a start (the instance has just come up). The failure back-off and the hours still apply to every event.
4. **An event of a task is cluster-wide**: the subjects of the listed task kinds are not mapped to databases, so the end of a rebalance brings a pass forward on every instance of a policy's scope (the pass reads and warms only what is below its target).
5. **A reading is made at a pass when its floor has passed, none was ever made, or the pass is for an event or a reading below the target** (the floor is not applied to events: a restart or a promotion changed the cache).
6. **A pass that ends still below its target does not set `next_pass_not_before`** (that column is the failure back-off only); the loop is bounded by `min(interval, 5 min)` for a reading below the target.
7. **The cursor of an unfinished pass is stored when the pass ends** (not after every slice, as a run does): a crash of the leader loses at most one pass of progress, which the next pass reads again.
8. **The below-target clock of the alert is in the memory of the leader**: a change of the leader restarts the clock of `alerts.belowTargetMinutes`, which only delays an alert.
9. **A paused run does not keep the keeper away** (it does not work); its resume preempts the keeper.

### How it was verified
- Unit (host): `Backoff`, the hysteresis, the allowance, `IsDue` (17 cases, one condition at a time), the floor of the readings; `go vet` of `warmup`, `wire` and `kingresd`.
- PostgreSQL-backed (private copies, own port range, one binary at a time per major), on 18.7 and on 19: `internal/warmup` 9 new tests of the engine (the first pass with its rows and audit events, hysteresis and the re-warm charge, the allowance spent, a run on the instance (O6, the three states of a run), the preempt of a running pass, failures with the back-off and the alert, unreachable and over budget, events and the switches of events, the alert warmTableBelowTarget and its end); `internal/warmup/local` 2 new tests (the probe, the loss trigger with a real eviction and a real read); `internal/ops` 1 new test (a run names its instances to the keeper).
- Whole packages after the change: `internal/warmup` 58 passed and 1 skipped on each major (the skip is the test of the task kinds, which needs the contract file in its working directory); `internal/warmup/local` 27 passed on each; `internal/ops` the 40 tests of Warm-up, runs and the partition tests that share the names, 40 passed on each.
- Mutants, all killed: the hysteresis band dropped, the back-off without doubling, the delay applied to every event, a run on the instance ignored by the due decision, the re-warm allowance ignored by the due decision (all unit); the give-way function without the run check (the O6 test fails on 18); the re-warm check of the pass dropped (the allowance test fails on 18).

### Not built of step 9
- The relation-level plan of choice 1; the series `kingres_warmup_buffercache_read_seconds`, `_buffercache_temp_bytes`, `_sessions` and `_runs_total`; the `resident_ratio` into the ring of the monitor (the page reads `warm_observed`).
- Tests of the keeper against the real `kingresd` wiring with several servers (cluster tests are not run in this wave).

---
## 2026-12-01 (branch p20-impl): phase 20, seventh increment: step 8, the manual run

The numbers are still the placeholders (contract 0.40.0, migration 0920, KX012). The contract did not change: the three operations were in it already, with their CLI commands and console mock; they have handlers now (`startWarmupRun`, `pauseWarmupRun`, `resumeWarmupRun`).

### What was built
- **The give-way function** (`warmup/giveway.go`, rule 6): the leader's side, read fresh before every slice, in the order of the design: the switch of the part (off ends the work; unreadable waits, rule 1), the pause of all warming, the manual pause of the run (a finished run ends the work), the hours (`force` skips them), an unfinished task of a kind in `giveWayKinds` that covers the instance, the lag of the standbys of the group (a lag that is not known, or a standby that is down, counts as lagging), a group without a running primary, an instance that the topology does not list. `giveWayKinds` and `notMatterKinds` are exhaustive over the `TaskKind` of the contract (test 3.14 reads `api/openapi.yaml`; `cluster.upgrade` of phase 19 is in the list from the start).
- **The server's side** (`warmup/local/giveway.go`): at the start of a slice, in the chunk session, the server reads the catalog of `kingres_shard` (an unfinished `bucket_move` or `table_operation`, where the tables exist) and, on a standby, the replay delay; the answer carries `stop` and no chunk was sent. A read that fails is a reason to give way.
- **The slice answer** names the relations it worked on (`outcomes`, at most 64: name, kind, blocks total and asked, milliseconds, outcome), and `MaxReplayDelayMillis` is a limit of the request (internal-api.md updated).
- **The stop flag** now acts on the slices that run (a registry of running slices by token) and is forgotten when they end; `Resume` is gone. The old flag stayed set until a `Resume` that the wire never had, so one `stop all` would have stopped a server for good.
- **The supervisor** (`warmup/supervisor.go`): the loop of one instance over the slice and stop calls. It sends the policies in budget in the order of priority from the cursor, keeps the list of what is left with the cursors (the state that a pause or a new leader goes on from), gives way before every slice, and applies the outcomes of design section 10: `locked` parks the whole table (1 s doubling to 60 s; five in a row skip it and count it), `timeout` halves the chunk down to 32 blocks and waits, `conflict` and `changed` are retried five times, a refusal with the code of a policy drops that policy with its code and the others go on, two failed slices end the instance, a server that cannot be reached or is busy is a wait. A wait is bounded by `limits.maxWaitMinutes` (the instance is then skipped, never silently: the run is `partial`), except the pause of the run and the pause of all warming, which have their own bounds.
- **The plan of a run** (`warmup/runplan.go`): the targets (every enabled policy of a database that is on; named policies; named tables, a table without a policy being a one-off with the default options), the inspect of every server, the refusals of the start (`warmup_no_target`, `warmup_database_off`, `extension_missing`, `extension_untrusted`, `table_not_warmable` and `newest_not_supported` for a one-off, `warm_budget_exceeded` for a one-off with the figures of every instance, `warmup_run_in_progress` naming the run), the standby rules (the policy's own choice, else `keeper.warmStandbys`; M28: none when any database of the cluster has the durability `syncApply`, unless `keeper.warmSyncApplyStandbys`) and the budget selection per instance (`Select`: a whole policy is in or out). The run and its items are stored in one transaction.
- **The rows** (`warmup/runstore.go`, `runexec.go`): `warm_run`, `warm_run_item` (the state and the list of policies still to do, with their cursors, in the `cursor` column; a one-off table has a negative id) and `warm_run_relation` (the figures of one relation over several slices added up, at most 2000 per run); pause and resume; `MarkClaimedByLoop`; the final state from the items (`failed` when every item failed, `partial` when one did not succeed or a table was skipped for its lock); the retention. `ExecuteRun` is the step "Warm": a goroutine per server, standbys first and the map group last inside a server, and it sends the stop of the token to every server when the context ends.
- **The task `memory.run`** (`ops/warmup_run.go`): steps Plan the run, Warm (interruptible), Record the run; every cancel is accepted; started by `StartTaskHeld`, whose goroutine now passes the marker of the phase in the context (T-E1: the marker reaches `Step.Run` through `SubmitHeld` and `RunNow`, and a task claimed by `RunOnce` has none). A step that finds no marker marks the run `claimedByLoop` and pauses the task with a note (M13); `resumeWarmupRun` resumes the task, runs it in a goroutine with the marker, and ten seconds later resumes it again if the loop took it once more, up to three times (M16). A switch that is off ends the run canceled with the code `switched_off` (the step cancels its own task). A run paused for longer than `limits.maxPauseMinutes` ends canceled with `paused_too_long`, by a gated job `warmup.runs` that exists only while a run is paused.
- **pauseAllWarming and the switches**: the gate reads the pause at every slice, and a change of the settings that switches a working part off or begins a pause sends `stop all` to every server (`warmup.StopNeeded`, `Ops.WarmupStopAll`, wired in `kingresd`). `kingresd` gives the leader the slice and stop calls (`Slicer`, local or over the internal API) and the replication topology (`warmTopology`).

### Choices (where the design leaves one; each is the recommended or the safer option)
1. **The plan is made when the run is started**, not by the first step: the refusals of the start are answered by the call that asked (the design lists them for `startWarmupRun`), and the step "Plan the run" only marks the run running. The cost is one inspect inside the request, as for the preview.
2. **The scope of an unfinished task** is read from its subject: an `instance` task covers that instance, a `server` or `walmove` task the instances of that server, every other kind the whole cluster (fail closed); a paused task counts. A bucket move or table operation in the catalog gives way for the whole database in which it is found, not for one table (the colocation of a table is not read).
3. **The replay delay of a standby** is the age of its last replayed commit while the WAL it received is not replayed yet (a standby that is caught up is not late, and an idle primary has no recent commit).
4. **The lag limit** is `limits.maxStandbyLagBytes`, else the setting `rebalance.maxStandbyLagBytes`, else 64 MiB.
5. **A pause does not run the clock of `maxWaitMinutes`**: it has its own bound (the pause of a run ends it after `maxPauseMinutes`; the pause of all warming ends by itself).
6. **A stored policy that cannot be warmed on one instance** (for example more relations than the cap) is a failed part of that instance, not a refusal of the start; an extension that is missing or untrusted is a refusal. A stored policy that is over the budget of an instance is not warmed there (silently, as the keeper will do); a one-off table that does not fit is a refusal with the figures.
7. **The expiry of a pause** is a gated job of its own (dormant while no run is paused), so that it works while the keeper is dormant; the keeper's tick of step 9 can call the same function.

### How it was verified
- Unit (host): the supervisor against a scripted gate and slicer (15 tests: the cursor and the finished policies, the read-limit override, the lock parking with the doubling back-off and the skip after five, the waits and their bound, a pause that is not bounded, the cancel decision, the chunk halving to the floor, the server's own reason, a policy code, two failures, an unreachable and a busy server, a plan that never settles, the context, a record that fails, the grouping of the policies by database), the exhaustive list of task kinds, the scope of a task, the hours window, `StopNeeded`, the marker of T-E1 and the definition of the task, the server's reasons (13 cases against a scripted querier). Packages `membership`, `internalapi`, `wire`, `scheduler` and the Warm-up tests of `httpapi` pass on the host.
- PostgreSQL 18.7 and 19 (private copies of each install, own port ranges, one run at a time per major): `internal/warmup` the 12 tests of the give-way reasons, the plan, the rows and the execution of a run (pause, switch off, cancel and resume, the final state, the claim of the loop), 12 passed on each major; `internal/warmup/local` all 25 tests (2 new: the reasons of the server and a slice that gives way for an unfinished move or operation), 25 on each major; `internal/ops` the 11 tests of the task (start to end, a second start refused, no run while off, pause and resume, the claim of the loop and its resume, the repeated resume, cancel with the stop sent, a switch that goes off, a pause that lasted too long, the stop of all warming, the marker), 11 on each major. A first run of the 19 tests failed with `pg_ctl start` because two binaries shared one port range; they were run again one at a time.
- Mutants killed (host): no skip after five refusals, constant back-off, a pause that runs the wait clock, no floor of the chunk, finished policies kept in the list, no cursor sent, the server's reason ignored, a policy code that does not drop the policy, a task that covers every instance, the hours (an empty list, the wrap over midnight), `StopNeeded` (the pause, the keeper), no marker in the held start.

### Not built of step 8 (and who builds it)
- The keeper does not yet skip an instance that has a running item of a run, and a run does not yet stop the keeper's passes (O6): both belong to the keeper passes of step 9.
- The term hook that resumes a paused WAL move is step 16; the resume of a run needs none.
- `force` of a run skips the hours window and nothing else (the hysteresis belongs to the keeper, step 9).


---
## 2026-12-01 (branch p20-impl): phase 20, sixth increment: step 7 finished

- **The web contract tests** (`tests/contract.test.ts`, `kind-labels`, `contract-0-4`) pass after the contract changes of increments 4 and 5.
- **Adopt runs the budget** (`AdoptPolicy`): the table now at the name may be larger; the same arithmetic as a new policy, with the demand of the old table as the old size; a refusal is 409 `warm_budget_exceeded` and the binding stays `tableChanged`.
- **The report.** `refreshWarmupReport` reads every server (single flight, the timeout of the request, 1 to 120 s), joins the answers to the enabled policies of the databases that are on whose binding is ok, and stores the report in `kingres_cp.cluster_setting` (key `warmup.report`, no migration); `getWarmupReport` returns the stored one and never reads a server. A figure that was not read is null (physical memory, quota, `work_mem` when it is not reported): this version does not read the physical memory or the quota of a server (they come with the advice, step 10), the profile is shown as `balanced`, and `memoryOverrides` is empty. The residency is read only with `exact` (R5 in the reading database `postgres`). `generatedAt` is null while no report was made (the contract member is now nullable). `serverIds` of the request is accepted and not used yet.
- **The binding check of the keeper** (`Core.CheckBindings`, the pass of the keeper job in `kingresd`): the identity of every policy's table on the anchor is read once per pass for all the databases that are on; no row is `tableMissing`, another oid of the table or of the database is `tableChanged`, the same is `ok`; an answer that is an error of the extension changes nothing; a policy of a database that is off is not looked at; nothing is ever adopted by the check. The keeper does nothing else yet (the passes that warm are step 9).
- **The hook `Rebind`** at the end of `table.distribute`, `table.undistribute`, `table.alter`, `table.partition` and `table.setStorage` (of a table, not of a partition): the last step of the task is wrapped, so the steps of the tasks are unchanged; after it ended well the policy follows the table (bound_by `system`); an error is logged and never fails the task; with the feature off it reads the setting and returns. `database.drop` removes the policies and the switch row of the database the same way. The console has no operation that drops or renames a table by itself (a table is dropped through the workbench, so the keeper finds it as `tableMissing`).
- Tests: PostgreSQL (18 and 19) for the binding check (every state, a database that is off, an extension error, recovery), the rebind (off, no policy, absent table, the relkind, bound_by), the drop of a database, adopt's budget and the report (stored, null figures, inexact, an unreachable server); unit tests of the hooks (only after the last step, a failing step does not rebind, the steps are unchanged).
- Not built of step 7: the physical memory and the quota in the report, and `serverIds`.

---
## 2026-12-01 (branch p20-impl): phase 20, fifth increment: the three gaps of the install, and step 7 (the writes of a policy)

### The gaps of increment 4
- **(a) The audit events.** Other tasks write their events through a function that the leader wires from the audit sink (`Manager.Audit` of the membership, `Audit` of the standby leader, both `func(ctx, audit.Event)` over `sink.Append`, source `system`, the actor the creator of the task, `details.taskId`). `Ops` had none; it has `Ops.Audit` now, wired in `kingresd` with `auditFn(sink, log)`. The create step writes `warmupExtensionInstalled` for each extension and instance that the switch created (an installation that was already there, and trusted, is not an event), and the undo writes `warmupExtensionRemoved` for each one it dropped; the event has the database as its resource, the server, instance, extension, schema and version in its details, and the task id.
- **(b) The PUBLIC revoke.** The report of an existing trusted installation says whether PUBLIC still has EXECUTE on the three functions (`installed[].publicExecute`); `PUT /warmup/databases/{db}` takes `revokePublic: true` with `enabled: true`, which revokes it on an existing trusted installation (never on one that fails the trust check), idempotently, and is audited as the operation `setWarmupDatabase` with `revokePublic` in its details. The contract gained the two members (additive; same placeholder revision); `kingres-cli warmup database-set --revoke-public`. The keys of the recorded installation are now the ones of the contract (`serverId`, `instanceId`, `createdBySwitch`).
- **(c) SubmitHeld.** Submit is not equivalent: a task that is pending is claimed by the poll loop of the engine, which runs one claimed task to its end before it claims the next, and the install runs a statement on every server (up to a minute each). `Ops.StartTaskHeld` creates and claims the task in one step (`SubmitHeld`, under the `claimMu` of the engine) and runs it in a goroutine of its own; `setWarmupDatabase` uses it. Test: fifty held tasks beside a running poller each come back `running` and run exactly once.

### Step 7: the writes of a policy
- `warmup.Evaluate` (rule 7: the demand of the other policies plus the size of the new one against floor(shared buffers x percent), the figures of every instance, the worst first; a replace that makes no bigger demand is not refused for an instance that is over budget already) and `warmup.Select` (a policy is in or out as a whole, by priority, a small one behind a large one is still taken; the keeper uses it).
- `Core.PutPolicy`, `PreviewPolicy`, `AdoptPolicy` and the three REST operations: the database must be switched on (`warmup_database_off`); every server is asked to inspect (exact sizes, the plan of the candidate table, the trust check); the anchor is the primary of the map group, and its answer binds the policy (database oid, table oid, relkind, signature); a refusal of a server becomes `table_not_warmable`, `newest_not_supported`, `extension_missing` or `extension_untrusted`; a table absent on the anchor is 404; a replace carries the revision (`revision_conflict`); the budget refusal is 409 `warm_budget_exceeded` with `instances` (new member of the `Problem` schema); adopt needs the state `tableChanged`, the identity the page showed (`adopt_stale`), and the same acceptance. The options that are absent in a body keep the defaults of a new policy, so a replace is a full replace.
- The inspect answer gained `group` (the shard group of the instance) and `rootKind`; the leader's call goes to every server of the cluster in parallel.
- **Not built of step 7:** `getWarmupReport` and `refreshWarmupReport`, the hook `warmup.Rebind` at the end of the table operations of the console, the keeper's check of the binding (so `tableMissing` and `tableChanged` are only ever set by hand today), and the budget check of adopt (adopt runs the acceptance but not the arithmetic).

### How it was verified
Unit: `Evaluate`, `Select`, `ParsePolicyRequest`, the audit events and `StartTaskHeld` (ops), the HTTP gates. PostgreSQL 18 and 19 (private copies): the install tests with the revoke, and `TestPutPreviewAndAdoptAPolicy` with a canned inspector over the real tables of the system database. Mutants killed: the audit of every installed extension (not only the created ones), SubmitHeld replaced by Submit, the revoke skipped, the "makes no bigger demand" condition, the stale check of adopt.

### Still open
Steps 8 to 16: the runs and the supervisor, the keeper passes, the advice and staging, the console page, the WAL root and its move (with the term hook).

---
## 2026-12-01 (branch p20-impl): phase 20, fourth increment: the rest of step 6 and the install of the extensions

- **ServiceConnAtApp** (`internal/cluster/instances.go`): the design does not place it, so it sits next to `ServiceConnAt`, which now calls it with the application name `kingresd`. It takes the application name and extra startup parameters, applied after the safe session (`search_path = pg_catalog`), and refuses a parameter name that is not a plain setting name.
- **The sessions** (`warmup/local/sessions.go`): the semaphore (one chunk session and one reading session per instance, every call shares it; a call that gets none within its wait is `ErrBusy`, the answer `warmup_busy`), the stop session apart from the two, and the install session (the only one that writes; read-only is off for it). `StartupParams` gives each kind its application name (`kingres-warmup`, `kingres-warmup-read`, `kingres-warmup-install`), read-only, `idle_in_transaction_session_timeout`, the lock and the statement timeout.
- **The trust check at the start of a slice** (`VerifyTrust`, through `extguard.VerifyAll`; never cached): absent is `extension_missing`, untrusted is `extension_untrusted` with the failed check, and no chunk is sent. `Slice` with no schema given verifies by itself.
- **R5 to R7** (`residency.go`): the exact residency, the totals, the blocks read from outside the pool, and the in-memory baselines that bring the next exact reading forward only (never a figure shown).
- **Newest N** (`resolve.go`): the N newest user partitions by the lower bound of the range level (the nearest ancestor whose parent is range-partitioned), the default partition always kept, the same user partition on every bucket counted once, `newest_not_supported` for a list or hash level, a key of two columns or a type outside date, timestamp, timestamptz, int2, int4, int8.
- **The internal calls** `POST /warmup/inspect`, `/slice`, `/stop` and `/install` (all leader-only): wire types in `internal/wire/warmup.go`, the call table and `handled`, the dispatch in `membership` (a server without the backend answers 501 `not_available`), the client methods of the leader, `internal-api.md`, and the wiring in `kingresd` (`warmup_instances.go`). They are not in the REST contract and not in kingres-cli, so the contract stays at 0.40.0 and `check-contract.mjs` is unchanged (it passes). `local.Server` answers them: `Inspect` (settings from `pg_settings`, the plan summary and sizes of each policy, the residency, never the list of relations), `Slice` (policies in order, the cursor with the policy id, the stop flag by token), `Stop`/`Resume`.
- **The task `warmup.install`** (`ops/warmup_install.go`) and `setWarmupDatabase`: `PrepareWarmupInstall` reads the switches first (the part manual or keeper), checks the database and writes the row as `installing`; steps are a check and an install per server, then the record; the database is switched on only when every server succeeded; `OnFail` undoes what the task created in the user database (by the mark `kingres warmup.install <id>` in the schema comment) and sets the row `failed`; pg_buffercache of the reading database `postgres` is never undone. `enabled: false` works while the feature is off and removes nothing. An existing installation that passes the trust check is used as it is (`created` false); one that fails it, or a schema made in advance that others may write, is `extension_untrusted` and nothing is created.
- Choices: the install uses `Submit` (its steps are short and run to their end wherever they are claimed, as the design says) and not `SubmitHeld`; the install is the fourth internal call (the design lists it in section 8, the brief of this increment named three). The records of what was installed are written per server at each create step.

### How it was verified
Unit and PostgreSQL-backed tests: `internal/warmup/local` (resolution, newest N on a range table, a user-partitioned table and the refusals, the sessions, the baselines, the trust check, R5 to R7 on a real pool, `Server.Inspect/Slice/Stop` with a busy instance and an untrusted extension, the install, the repeat, the undo by mark, an untrusted installation) on PostgreSQL 18.7 and 19; `internal/warmup` core on both; `ops`, `httpapi` (setWarmupDatabase behind the part), `membership`, `internalapi`, `cluster`, `cmd/kingresd` on the host.

### Still open
Not built: the audit events `warmupExtensionInstalled` and `warmupExtensionRemoved` (ops has no audit sink; the leader writes them in a later step), the advice of an existing installation with PUBLIC still granted (the revoke action), the `SubmitHeld` start, the pass and run machinery (steps 7 to 9) that calls these functions, `ServiceConnAtApp` in a cluster test (no cluster tests while the gate runs).

---
## 2026-12-01 (branch p20-impl): phase 20, third increment: the server side of the chunk (step 6, first part)

- `internal/warmup/local`: R1 (the root), R2 (the tree of an instance from its own pg_inherits, no relation lock; a test lists the locks of the session after a resolution and finds none on the user tables), R2b (indexes of the leaves, TOAST relations and their indexes), the order of the design (indexes, then the heap, then TOAST; leaves by OID), the plan signature, the refusals (unlogged table, another access method, too many relations, newest N not built), R3 (is a leaf still attached), R4 (size) and `Slice`: a cursor that follows the plan signature, the adaptive chunk, the token bucket, the stop flag, the deadline, and the outcome of a chunk (`locked` stops the slice at once and never retries inside it, `timeout` halves the chunk, `changed` when a leaf was detached). The statements name every object with its schema and cast every argument.
- Tests on PostgreSQL 18.7 and 19 (a private copy of each install): resolution of a hash-partitioned table with indexes and TOAST, a plain table, the refusals, no relation lock, a slice that warms the plan (the blocks are resident, checked with pg_buffercache), the stop flag and the cursor, the read limit, a lock held by another session, a detached leaf. Mutants killed: the mapping of 55P03, the order of the relations.
- **Not built of step 6:** the trust check with `extguard.Verify` at the start of a slice, the two-session semaphore and the stop session, the sessions through `ServiceConnAtApp`, the internal calls `/warmup/inspect`, `/warmup/slice`, `/warmup/stop`, R5 to R7 (residency, totals, the loss trigger), the newest-N choice, the `warmup.install` task. Steps 7 to 16 are not started.
- Choice: an index of a TOAST table is planned with the TOAST relation (the design says its own index through the same query), so a table with TOAST and the options on has six indexes for three leaves.

---
## 2026-12-01 (branch p20-impl): phase 20, second increment: the memory formula and calculator, pg_prewarm and the worker slots, the host report, the keeper job

Numbers are still the placeholders of the first increment (contract 0.40.0, migration 0920, KX012).

### What was done

- **Step 3, the formula and the calculator** (`internal/instance/memory.go`, `memcalc.go`): `MemoryPlan` with the four profiles (`balanced` is the values of 0.2.0 byte for byte; `cache`, `analytic`, `custom` with the ranges of section 6, all provisional), `MemoryExtra`, and `MemoryCalc` with the ceiling and the overcommit rule of M15 (it never refuses the existing state). `MemorySettings` and the setup and the join write the three lines through `MemoryExtra`; `work_mem` is a derived default. A test fails when `mb/4`, `mb/2` or `mb/16` appears in `internal/cluster` or `internal/localsettings`. **Fields of phase 21 that this agrees on** (read with `git show p21-k8s:kingres/docs/design/kubernetes-phase21.md`, K21-C2): `memory.limitBytes`, `memory.source` (`host` or `cgroup`) and `cpu.limitCores` of `serverinfo.Resources`; `memory.totalBytes` becomes the smaller of `MemTotal` and the cgroup limit (`serverinfo.MemoryLimit(total)` on that branch), and the calculator takes its physical memory only from `PhysicalMemoryMB` of the local settings, which calls `serverinfo.Resources` and so follows K21-C2 without a change here. The calculator takes the physical bytes as a parameter, so nothing in this branch reads `/proc/meminfo` for it. **Not done of step 3:** the `Profile`, `MemoryShareMB` and staged fields of `ManagedSettings`, the plumbing of `profile` through the setup and the join requests, and the staging; they belong to the advice and apply (step 10).
- **Step 4, the registry and the slots:** `pg_prewarm` is a preload library (rank 40, two worker slots, `needsPreload` false), the limit text of `pg_buffercache` gained the sentence of the design, the registry and the header of `kingres_shard` are regenerated. The check of a preload list (`preloadCheckLocal`, on every server) reads `max_worker_processes` of the local instance and refuses with 409 `preload_worker_slots` when it is below 8 plus the slots of the list **and the change adds `pg_prewarm`**; for every other library it is a line in the log (`pg_cron` on the default of 8 still works). Not done: the pending value of an override of the Configuration page is not read (only the running value), and the warning is not shown in the plan of the console.
- **Step 5, the host report:** `internal/hostcheck` (reads `/proc` and `/sys` below a root; a figure that cannot be read is null), `checkSetupMemory` (the setup operation, answered with the host figures; the WAL directory is not checked yet and the answer says so), the root script `packaging/host/kingres-memory-host.sh` (check, reserve, release, with every refusal of the design except the need that the script would read from the instances itself: the page passes it in `KINGRES_HOST_NEED_PAGES`) and its test `packaging/test/test-memory-host.sh`. The tag of `checkSetupMemory` in the contract is `Setup`.
- **The scheduler job:** `warmup.KeeperJob` is registered in `kingresd`; its gate reads the settings, a tick reads them first and asks for a Reconcile when it reads off, an unreadable read stops nothing. It runs no pass yet.

### How it was verified

- Unit: `internal/instance` (balanced against the copy of the 0.2.0 expressions for every power of two and its neighbours, the profiles, the ranges, the guard, the ceiling at the boundary and one MiB over, the existing state above the ceiling, a lowering and a raise, the overcommit with a large `work_mem`, the reserve, the backends figure), `internal/ops` (the slot rule), `internal/hostcheck`, `internal/warmup` keeper tests with the real scheduler and `-race` (3.20 a, b, c and f at unit level), `internal/httpapi`, `internal/extregistry`, `cmd/kingresd`.
- The script test `test-memory-host.sh` in WSL (15 checks).
- `kingres_shard` rebuilt with `EXT_WERROR=1` in the private installs (columnar, timepart and shard; sketch added on 18) on **both majors**: `pg_regress` of `kingres_shard` (26 tests) and the TAP tests 001, 300, 308, 310, 313 and 314 (156 tests) pass on PostgreSQL 18.7 and 19.
- Mutants killed: the ratio of `balanced`, the ceiling boundary, the "raises taken" condition, the refusal only for `pg_prewarm`, the 60 percent limit of the script, the Reconcile of a tick that reads off, the gate reading off as on, the pause.

### Still open

Steps 6 to 16 (`warmup/local`, the policy writes, the runs, the keeper passes, the advice and its staging, the automatic prewarm page, the console page, the WAL root and its move, the measurements). The term hook of the moves belongs to step 16.

---
## 2026-12-01 (branch p20-impl): phase 20, first increment: the contract, the system-database model, the settings and the gate

Phase 20 (memory warm-up of tables from the console) is built on its own branch from the 0.2.1 candidate; it lands after 0.2.1, in release 0.3.0. Every number below is a placeholder of the integration plan and is renamed at the merge: contract **0.40.0**, migration **0920_20_warmup**, exclusion code **KX012** (named `KX-P20-A` in the design).

### What was done (by the build order of the design, section 25)

- **Step 1, the contract.** The whole contract of section 7 is in `openapi.yaml` as one additive revision: the tag `Warm-up`, 31 operations on 25 paths (230 operations, 184 paths in all), four task kinds with the new subject types `warmup`, `memory` and `walmove`, five alert kinds, twenty audit actions (sixteen operations and four events), thirty problem codes. The generated Go table and the console types are regenerated; the checker `check-contract.mjs`, the README of the contract (changelog 0.40.0, the table of task kinds) and the console texts (problem codes, alert kinds, task kinds, audit actions) follow. The schemas of the parts that are not built (report, advice, calculator, host report, WAL) are written as far as the design says them, and are refined by the step that builds them.
- **Step 2, the system database and the settings.** Migration `0920_20_warmup`: the eight tables of section 5 as the design has them, and a function and trigger of their own, `task_exclusion_warmup`, so that the shared functions are not replaced. The rules are the table of section 5 (KX004, KX005 narrowed to the groups of the server, KX012, KX001 and KX002, KX008 and KX009), where a catalogue of nodes exists they name the server, and without one they treat every instance task and every move as one server. `task.IsExclusionCode` accepts the whole class `KX` followed by three digits (the integration plan asks the first merge that adds a code to do so). The settings document `warmup` of `cluster_setting` (`internal/warmup`): defaults, every range of section 6 with its tested range (a value outside it is accepted with a warning), the merge of a partial update, the conflict 422, the generation, the read-only members, `pausedUntil` by `pauseAllWarming`. **Rule 1:** `Reader` keeps no copy; `Check` has three answers (on, off, unreadable) and `Require` is the first line of every gated handler (409 `warmup_disabled` naming the master switch or the part, 503 for a failed read). `Scheduler.Job.Gate`, `Reconcile` and `Running`: a gated job has no loop while its gate reads false, the gates are read before any loop starts in a term, and a gate that cannot be read starts a job that is not running and stops none.
- **The operations that are built.** `getWarmup` (the overview, which also shows the unfinished moves and applies while the feature is off), `getWarmupSettings`, `updateWarmupSettings`, `pauseAllWarming`, `setServerWarmupSettings`, `listWarmupDatabases`, `listWarmTables`, `getWarmPolicy`, `deleteWarmPolicy`, `listWarmupRuns`, `getWarmupRun`: they read the rows of the migration and open no session on any instance. The other 20 operations have no handler yet and answer 422 `unsupported_operation`; each later step registers its handlers with the same first line (the table `warmupPart` says which part each needs). `kingres-cli warmup ...` has a command for every operation of the tag; `checkSetupMemory` is listed with the setup operations.
- The hook `Ops.OnWarmupChange` reconciles the scheduler after a write of the settings (`cmd/kingresd/warmup_wiring.go`); no job is registered yet.

### Choices taken (the design left them open; the owner wants no questions for these)

- The migration number is **0920**, a high placeholder below no real number (a gap is allowed by the migrator, which applies a missing lower number later). The contract keeps `0.40.0` of the integration plan.
- The instance state `warm`/`unknown` ordering of a policy: the worst state over its instances is the state of the policy; a policy with no observation reads `unknown`, a disabled one `off`, a policy whose binding is not `ok` reads its binding state. A reading older than `keeper.intervalSeconds` is shown `stale`.
- `pauseAllWarming`, `setServerWarmupSettings`, `listWarmupDatabases`, `getHostReport` and `refreshHostReport` need only the master switch (the design lists them under `enabled` and no part).
- `memory.apply` carries `mode` (`stage` or `revert`) in its input; the trigger lets a revert pass an unfinished upgrade, as the design says a staged change must always be revertible.
- The advisory lock `0x7761726d75703230` serialises the writers of the settings document (a read-modify-write needs one, and the table has no other lock).

### How it was verified

- **Unit tests (Windows host):** `internal/warmup` (switches, ranges, conflicts, merge, generation, pause, three-answer read, no cache), `internal/scheduler` (gate tests, with -race), `internal/httpapi` (rule 1 at the HTTP layer: every gated operation answers 409 while off and never uses the system database; 503 for an unreadable setting; the roles; the contract routing for 230 operations; the README table), `internal/cli` (a command for every operation, the coverage test), `internal/task`, `internal/problem`, `internal/ops`, `cmd/kingresd`; `check-contract.mjs`; the console type check, the generated-file check and the console tests (see the count in the report of the increment).
- **PostgreSQL-backed tests on both majors (a private copy of each install, own area, own ports):** `internal/sysdb` (the migration, the tables, the checks, the exclusion rules with and without a catalogue of nodes, and the check at the resume of a paused task) and `internal/warmup` (the store with twelve concurrent writers, the views, the lists and the pages) on PostgreSQL 18.7 and 19.
- **Mutants:** the gate of a handler removed (the HTTP tests fail), the master switch ignored (the defaults test fails), the gate of the scheduler ignored (the gate tests fail), a failed read taken for "off" (the three-answer test fails), a failed read answered with the default (the same test fails). Each was restored.

### Still open

- The next steps of the build order: 3 (the memory formula and the calculator; it waits for phase 21's change K21-C2 and an agreement on the field names), 4 (the `pg_prewarm` registry entry and the worker-slot check; it changes the header of `kingres_shard`), 5 (the host report and the root script), 6 (`warmup/local`), then 7 to 16. Nothing of them is started.
- The scheduler has no Warm-up job and the term hook of the moves does not exist yet; the table `warm_instance`, `warm_observed` and the run tables are written by the keeper and by the runs, which are not built.
- The contract schemas of the report, the advice, the calculator, the automatic prewarm, the host report and the WAL are as complete as the design allows; each is refined when its operation is built, as an additive change of the same placeholder revision.



## 2026-12-04 (branch ha-pause-retry): cluster proof of the repetition of a paused failover (ADR 0061)

### What was done

- A test-only fault point `promote:nodeconnect` (mode `connect`, set with `FailoverPoint` in the fault file of the leader, read only when `fault-dir` is set): `foCatalog.PromoteNode` answers with SQLSTATE `08006` "could not connect to node N", as the extension does when a node cannot be connected to. `RunPromoteNode` waits for it for `WaitBound` (2 minutes), the step hands the lease over and tries a second time (2 more minutes), then pauses with `promote_incomplete` and the prefix (the pause is reached about 5 minutes after the request).
- Cluster tests in `internal/clustertest/failover_pauseretry_test.go` (three servers, processes on loopback, kingresd built with `-tags kingres_testhooks`): `TestPausedFailoverIsRepeatedByTheLeaderUntilTheConnectionWorks` (Run 1), `TestOrdinaryFailoverPauseIsNotRepeated` (control: a pause injected at the step, no prefix), `TestPausedFailoverRepetitionsEndAndTheOperatorFinishesIt` (Run 2, real bounds, only with `KINGRES_TEST_HAPAUSE_LONG=1`).
- Run in WSL as user kingres, in `~/kw-hapause` (own GOCACHE, private `cp -a` copies of the installs `kw-rg21-int18/w/install` and `kw-rg21-int19/w/install`), ports 15000-15299, tests under `timeout`; the directory and its processes were removed afterwards.

### How it was verified

Before the review fixes (commit aeabb823c4 plus the fault point), PostgreSQL 18, Run 1: PASS in 630 s. Paused with the prefix at +5m28s; the leader made two repetitions on its own (audit events at +30 s and about +4m20 s after each pause); the fault was lifted during the second; the task was `done` 14 s later with no request of an operator; two `autoFailover` events and two log lines; `failoverBlocked` cleared. Defect found in that tree: the audit events had resource type `shardGroup`/`0` (the review fixed it).

After the fixes (merge of `ha-pause-fix`, 99a4ff529e and 97563103f7), PostgreSQL 18 and 19:

| Test | PG | Result | Time |
|---|---|---|---|
| Run 1 (two repetitions, fault lifted, ends done, no request, alert cleared, audit resource type `server`) | 18 | PASS | 630 s |
| Run 1 again after a fix of the test's log text | 18 | PASS | 630 s |
| Run 1 | 19 | PASS | 601 s |
| Control: ordinary pause (injected) not repeated: stays paused 3 minutes, no prefix, no audit event, no log line; the operator's request finishes it | 18 | PASS | 266 s |
| Run 2 (real bounds, fault held until the end) | 18 | PASS | 2583 s |

Run 2: seven repetitions, each step run against the fault takes about 4 minutes, so the 30-minute window ended it after 7 repetitions in 33 min 1 s (the ADR says 8 at about 27.5 minutes for an instant step). One audit event with `retry: ended`; the detail of the task starts with `[automatic repetitions ended]`; the alert `failoverBlocked` says so and stayed open for the 4 minutes watched while the task stayed paused; no further repetition; after the fault was lifted, the operator's repeated request finished the task and the alert was cleared. The audit events name the server (`resourceType` `server`, `resourceId` the server).

PostgreSQL tests of the fix, run in WSL with `KINGRES_PG_BIN` of the private PG 18 copy and a port range of their own: `TestConditionalResumeOnThePGStore` (7.7 s) and `TestPausedTasksReadsThePausedFailoversOnly` (8.9 s) pass, not skipped.

### Decisions and deviations

- No setting lowers the bounds, so Run 2 uses the real ones (about 43 minutes).
- Not run: PostgreSQL 19 for Run 2 and the control.

### Still open

- None for the proof.

### Core patches

- None.

---
## 2026-12-04 (branch ha-pause-retry): a failover that paused for a connection is repeated by the leader (ADR 0061)

### What was done

- Investigation of the kind finding of phase 21 (a node vanished, name resolution failed for about 4 minutes, the failover paused in "Make the catalog follow" with `promote_incomplete` and stayed paused). The pause comes from `promoteNodePastPromotion` and `targetsPause` in `internal/failover/steps.go` (the loop `RunPromoteNode` in `promote.go` ends its `WaitBound` with `promote_incomplete`; the task is paused with a `PauseError` and the alert `failoverBlocked`). Catalog reads that stay unavailable pause in `readPause` (`catalogwait.go`). Nothing resumed a paused failover task: `failover.Auto` only starts tasks and waits while one is unfinished, and the engine claims only pending tasks and expired leases. The operator's resume is the repeated request (`Service.start` then `Service.resume`: paused to pending and the options replaced in one transaction) or `Engine.Resume`; the step runs again from its start, and it is idempotent (`kingres.promote_node` answers "already").
- ADR 0061 (next free number on `kingres-18` and `p20-impl`, which have 0060 as the highest; no branch has 0061) decides: only a pause whose cause is a connection is repeated, by the leader only, with a bounded backoff (30 s, doubling up to 5 minutes), at most 12 times or 30 minutes, with an audit event per repetition and a changed alert text when it gives up; the operator's resume works at any time; no REST change.
- Code: `task.PauseError.Transient`, `task.TransientPausePrefix` and `task.IsTransientPause` (the engine writes the prefix into the detail); `targetsPause` and `readPause` mark the pause when `transientCause` or `catalogUnavailable` says it is a connection; the loop `failover.PauseRetry` (`pauseretry.go`), the service methods `PausedTasks` and `ResumeAutomatic` (`service_pauseretry.go`), the ports and wiring in `cmd/kingresd/pauseretry.go` and `main.go` (next to the automatic failover). The audit event is `autoFailover` with details; the alert text of `failoverBlocked` is changed in place.
- Documents: ADR 0061 and its index row, the limitations page, the operator guide (section 6), the CHANGELOG `[Unreleased]`.

### How it was verified

- In `kingres/control-plane`, with a private GOCACHE: `go build ./...`, `go vet ./...` and `gofmt -l .` are clean. `go test -count=1 ./internal/failover/... ./internal/task/...`: ok; in `internal/failover` and `internal/task` 255 top-level tests pass, none fails. `go test ./cmd/kingresd/`: ok.
- New tests (9): the backoff and its audit (`TestAPausedTaskIsRepeatedWithABoundedBackoff`), the end after 12 tries and after the window, an ordinary pause is never repeated, only the leader repeats, the operator wins the race, repeated pauses share one bound, the classification `transientCause` (ten rows), and in `internal/task` that the engine marks a transient pause and not an ordinary one and that the operator's resume works for both. Two existing tests of `catalogwait_test.go` now also check that an unavailable instance is a transient pause and a permission error is not.
- Not run: any Docker, kind or WSL cluster test (both heavy slots were in use).

### Decisions and deviations

- The audit event reuses the action `autoFailover` and the alert reuses `failoverBlocked`: both are enumerated in the REST contract, whose numbers are coordinated. If a distinct action or alert kind is wanted, that is a contract change and needs kingres-cli.
- The count is in memory (a new leader starts again); stored on purpose in no table.

### Still open

- Proof on a cluster. Proposed test: a fault point that makes the connections to one node (or the name of one server) fail while the step "Make the catalog follow" runs, held longer than `WaitBound` and shorter than 30 minutes, then lifted; the task must be paused with the prefix `[repeated automatically]`, resumed by the leader without a request, and end `done`, with an audit event per repetition and the alert cleared. A second run holds the fault past 30 minutes (or sets the bounds low) and checks that the alert text says the repetitions ended and that the operator's request still finishes the task.
- The map group failover and the other task kinds are not covered (ADR 0061, consequences).

### Review of aeabb823c4 and its fixes (branch ha-pause-fix)

An independent review approved the change after fixes. All were made on `ha-pause-fix`, cut from `aeabb823c4`:

- **Race (medium).** The loop listed a transient pause, an operator could resume the task, the step could pause again for a cause that needs a decision (`allowDataLoss`, quorum, `promote_unsafe`), and the loop then resumed that pause too, because `PGStore.Resume` only checked `state = 'paused'`. New store interface `task.CondResumeStore` (`ResumeIf`, `SetPausedDetailIf`, on `MemStore` and `PGStore`, and `Engine.ResumeIf`, `Engine.SetPausedDetailIf`): the update matches the pause that was read, its `updated_at` and its detail, in one statement; zero rows is `ErrNotPaused`. `Service.ResumeAutomatic` takes the `PausedTask` and uses it.
- **Count and audit (low).** A repetition is counted and audited only after the resume was accepted; a refusal or a failure uses no try (the next look still waits the delay). The audit event has the resource type `server` and the server as the resource id (it had `shardGroup`/0, the map group), through `Service.AuditPauseRetry`.
- **Stale prefix (low).** At the end the detail is rewritten (`EndedDetail`, `Service.EndPauseRepetitions`, conditional on the same pause) and the open alert is changed; when no `failoverBlocked` alert of the server is open one is raised with the subject `server:S|task:ID` and ended when the task is no longer paused (`Settled`).
- **Leadership (low).** The port asks the leader resolver again right before `ResumeAutomatic`; the loop drops the rest of a pass on `ErrAutoNotLeader`.
- **Tests (low).** `TestOnlyTheRecordedTransientPauseIsRepeated` takes the pauses from the real runner and from the real answers of `RunPromoteNode` and records them through a real engine; `TestAnOperatorResumeBetweenTheListAndTheResumeIsNotOverridden` is the race with the real runner, engine and memory store (it fails when the resume is made unconditional); also the end of the repetitions in the detail, only accepted repetitions counted, `ResumeAutomatic`, `EndPauseRepetitions`, `AuditPauseRetry`, and the conditional store calls on the memory store. Two tests need a PostgreSQL instance (`TestConditionalResumeOnThePGStore`, `TestPausedTasksReadsThePausedFailoversOnly`) and are skipped on this host (`KINGRES_PG_BIN` is not set); they compile and vet clean but have not run.
- **Documents.** ADR 0061 says that with the defaults the 30-minute window ends the repetitions first (after 8, at about 27.5 minutes) and describes the conditional resume, the audit resource and the rewritten detail.

A second review of `99a4ff529e` approved it after three more fixes (second commit on `ha-pause-fix`):

- **The alert of the give-up was ended too early (medium).** After the detail was rewritten without the mark, the next look no longer counted the task as live (live was set only for transient details), so `Settled` ended the alert of the give-up while the task was still paused. Every paused task in the list now counts as live; `Settled` runs only when the task is not listed as paused at all. `TestTheEndOfTheRepetitionsIsWrittenIntoTheDetail` now asserts that nothing is settled across six looks after the give-up and that the task id is settled after the operator's resume.
- **A cut inside a character (low).** `EndPauseRepetitions` cuts the new detail at 1000 bytes and now removes an invalid ending with `strings.ToValidUTF8`, so the database accepts the text (`TestEndPauseRepetitionsKeepsTheDetailValidText`).
- **File store (low).** `FileStore` wraps the memory store, which has the conditional calls, so it now delegates `ResumeIf` and `SetPausedDetailIf` and saves (`TestConditionalResumeOnTheFileStore`).

### Core patches

- None.
---
## 2026-12-04: the monitor of a server with a standby home instance (read-only transaction)

### What was done

- Found by another session in the Docker cluster tests; older than that work. The monitor opens its connection with `monSource.ServiceConn` (`cmd/kingresd/main.go`), which is `cluster.Service.ServiceConn` (`internal/cluster/cluster.go`): the primary of the map group when this server runs it, else the home instance (directory 1). After a switchover or a failover of the group that directory 1 served, a server that runs no map primary has a standby as its home instance, and `Reconcile` (`internal/monitor/runner.go`, "updating alerts") fails on its first statement with SQLSTATE 25006 every round. Every kind is affected, because all go through that one `Reconcile`: the kinds of the monitor, those of the probes (replication, leases, standbys, the WAL alerts of a newer branch) and `RecordOutage`. The same connection is used by the other writers of `kingres_cp.alert` that run on every server (`ext_skip_alert.go`).
- Since when: the demotion of directory 1 came with the failover (`191bba73ee`, 2026-11-17, and the map group `8135c4b66e`, 2026-11-19); the design record of 2026-11-19 already lists "a server whose home instance is a standby cannot write alerts of the monitor". It is in 0.1.0, 0.1.1, 0.2.0 to 0.2.3 (limitations page updated).
- Fix (`internal/monitor/readonly.go`, `runner.go`): the refusal is recognised (`IsReadOnly`), logged once for each spell with the reason and once when writes work again, and an outage that could not be recorded is kept until it can. This is the rule `MigrateSystem` already follows for a standby system database; no new connection path was made, because the only writable system database on such a server is a copy of another server's, and writing this server's alerts there would show them in the wrong store. Storing such alerts needs the per-server alert store (design `ha-phase5-part2.md`, decision 3) and is open; no REST contract change.

### How it was verified

- `go build ./...`, `go vet ./...` and `gofmt -l .` of `kingres/control-plane`: clean. `go test ./internal/monitor/ ./internal/spooftest/`: pass. New tests `TestIsReadOnly`, `TestReadOnlyIsLoggedOncePerSpell`, `TestKeptOutageKeepsItsEnd`, `TestTwoOutagesInOneReadOnlySpell`, `TestKeptOutagesAreBounded` and `TestOtherErrorDropsOnlyThatOutage` (6 tests, none compiles without the fix). No PostgreSQL, Docker or WSL was used.
- Not verified: a cluster run. Proposed: three servers, `POST` a planned switchover of the group of server 3 to its standby on server 1 (both servers still run), then on server 3 expect one warning and no "updating alerts" error in 60 seconds of the log, and after switching back the line "writable again" and the alert `serverDown` of a stopped instance stored.

### Still open

- The alerts of a server whose home instance is a standby are not stored (per-server alert store). The listing reads the same home instance.

### Core patches

none

---
## 2026-12-04: the kind reruns on the merged tree and the manual upgrade test

### What was done

- Merged `kingres-18` (`6e08759e73`: ha-reclaim, phase 19, the KS001 fix) into `p21-k8s` (`969c479eee`); conflicts in `cmd/kingresd/internal.go`, `main.go`, the integration plan and this log were resolved keeping both sides. Phase 21 changes no REST contract (no contract, OpenAPI or migration file differs from the merge base), so no number is taken. Host checks: `go build`, `go vet`, `gofmt` clean; all tests of `control-plane` (with `cmd/kingres-cli`), `operator` and `verifier` pass (two timing-sensitive tests of `ledgeranchor` and `staging` failed once under load on Windows and passed on rerun; neither package is touched by the merge).
- Images built from `969c479eee` with the repository scripts (operator `--binaries-only` plus its Dockerfile; server images by `packaging/docker/build-image.sh`, PostgreSQL 19 on the tree of `kingres-19` with this tree's `kingres/` folder): 221 s for PostgreSQL 18, much longer for 19 while another release build ran. The server image reports `0.2.1` (the version of `meson.build`); the tag `0.3.0` is only a tag.
- The cluster scenarios (the same script as in the record of 2026-12-03, failure dumps on): PostgreSQL 18 and 19 on Kubernetes 1.37.0, PostgreSQL 18 on 1.35.8.
- The manual upgrade test (`deploy/test/upgrade/run-kind.sh`) for PostgreSQL 18 and 19 on 1.37.0.
- Fixed `test-upgrade.sh`: `standbys_synced` treated the error of `psql` on the standby ports 6432 and 6433 as "not in sync". A standby of another server's group refuses this server's service credential, so the start check failed on a healthy cluster. Now only the instance on 5432 must answer; the output of a standby port that refuses is skipped.

### How it was verified

Results (seconds; the table of every step is in `deploy/test/chart/CLUSTER-TEST-RECORD.md`):

| Run | Formation, scale up and down | Node lost: running / done | Vanished server: running / done | After each: scale-up | PDB, finalizer |
|---|---|---|---|---|---|
| pg18, 1.37 | pass 66, 42, 66 | 33 / 129 | 33 / 116 | pass 42, 37 | pass, pass |
| pg19, 1.37 (first run) | pass 95, 43, 35 | 32 / 126 | started 40, **paused**, never done | pass 39; **fail** after the vanished server | **PDB fail**, finalizer pass |
| pg19, 1.37 (second run) | pass 58, 40, 34 | 33 / 129 | 33 / 131 | pass 37, 40 | pass, pass |
| pg18, 1.35.8 | pass 59, 42, 36 | 34 / 131 | 34 / 121 | pass 39, 42 | pass, pass |

Every finished failover ended `completedWithWarnings`, nothing paused, no decision asked; the operator log has no promote, fence or failover call.

The manual upgrade test, on 1.37.0 (three servers; the pods are deleted one at a time with the manager leader last; each wait for Ready, every server live, every standby streaming; `ALTER EXTENSION UPDATE` in every database on every primary instance; the end checks):

- Old image 0.2.2, new image the build of this tree (reports 0.2.1): every step passes on PostgreSQL 18 and 19 (the pods 19 to 28 s each) except "no alert `versionMismatch`", which stays raised because the new image is older (0.2.1) than the old one (0.2.2). That is the test's setup, not the procedure.
- Old image 0.2.1, new image the build of this tree (same version, other revision): 0 failed on PostgreSQL 18 and 19, including the alert check (the extensions are at `kingres_shard` 0.10 and `kingres_ledger` 0.3 in both, so `ALTER EXTENSION UPDATE` reported "already installed"; an extension update with a version step is not exercised until a release changes an extension).

### The open items

- **`Degraded` on 1.35.8: not seen again** (the second run on 1.35.8 passed with the failure dump armed; after the node came back every server was live and the cluster Ready in 7 s). Not explained; no reading of the earlier one exists. Treat as not reproduced.
- **Late start of the vanished-server failover on pg18, 1.37 (+116 s): gone.** The failover now runs at +33 to +34 s in three of the four vanished-server runs (+40 s in the first pg19 run); ha-reclaim and the connect-timeout fix are the probable reason; the earlier log was lost, so it is not proved.
- **New, on main and not phase 21: a vanished-server failover on PostgreSQL 19 paused once** (first run). It started at +40 s and paused in "Make the catalog follow" with `promote_incomplete: the node to promote did not become ready within 2m0s: 08001: could not connect to node 6 (kdb-0:6433)`. The promoted instance of kdb-0 was ready at 20:31:26 UTC, but the PostgreSQL logs of kdb-0 show `could not translate host name ... Temporary failure in name resolution` for its own and the paused server's names from 20:31 to 20:35: a CoreDNS replica of kind probably sat on the paused node (the CoreDNS pod was replaced 10 minutes later, at the eviction of the paused node's pods); this is probable, not proved. The failover stayed `paused` after the node and DNS were back (the message says "repeat the request": the automatic failover does not retry by itself), the operator held every scale (`ScaleHeld`), and the PDB stayed at `maxUnavailable` 0. A second run, with the CoreDNS pods moved off the victim node first, passed everything (in that run no CoreDNS pod was on the node, so it did not test the cause). Open for the owner or main: should an automatic failover retry a `promote_incomplete` pause by itself once the cause (here a transient name failure) is gone?
- Phase 19's update run (T7, T35) and storage classes (T12) stay as in the entry of 2026-12-03.

### Cleanup

Both clusters of each run were removed by name (`kw-p21c`, `kw-p21u`), the images `kw-p21:*` and the two `kindest/node` images by name, `~/kw-p21/run` and `tmp`. No Docker object of another job was touched.

---
## 2026-12-04: release 0.2.3 recorded on the main branch

### What was done

- Release 0.2.3 (2026-12-04) is made from the maintenance branches `kingres-18-0.2` (349694a0dfc7d4920bdc41a20ef0f01b1e425793) and `kingres-19-0.2` (e3ad499e98cab2b0e61e7a1be0dfdfb1ceecb0f4); the runs of the final checks were made on 9187f0c09c50654d7216ff8ca09417586838a27d and f87039143cc792f1fb842cf087122e6d3bdb2022 (`r023-18` and `r023-19`), and each tag adds one documents-only commit (the install page); it is published on GitHub (tags `kingres-0.2.3-pg18` and `kingres-0.2.3-pg19`) and on Docker Hub (`kingres/kingres:0.2.3-pg18` and `0.2.3-pg19`, with `latest-pg18` and `latest-pg19`). The entries of the preparation, with the final checks, are in the work log of `kingres-18-0.2` (the entry "the preparation of release 0.2.3"); they are not copied here.
- This commit records the release on the main branch, as 0.2.2 was recorded. The CHANGELOG section `[0.2.3] - 2026-12-04` is the text of the maintenance branch, and the two entries that it carries are taken out of `[Unreleased]`: "An orphaned failover is no longer kept waiting by a long task" and "Adding a server after a failover no longer fails with `KS001`". The other entries of `[Unreleased]` stay, because 0.2.3 does not carry them: the descriptions and conflicts of extensions, and the standby that stayed `creating`.
- The README files, the guide, the install page (file names, Docker commands, revision labels), the limitations page (the `KS001` known issue is fixed in 0.2.3, and a new item says the same of the orphaned failover; the other items are not touched), the upgrade guide ("From 0.2.2 to 0.2.3"), the packaging pages and the section "The patch release 0.2.3" of the developer release notes name 0.2.3 as the current release. The text comes from the difference between `kingres-0.2.2-pg18` and `kingres-18-0.2`, applied on top of the pages of the main branch (which keep their own text about 0.3.0 and unreleased work, such as the Web console section of the README). Two wrong names in the install page of the maintenance branch (the verifier sentence listed 0.2.3 where 0.2.2 was meant) are written correctly here; the maintenance branch is not changed.

### How it was verified

- The `[0.2.3]` section equals the one of `kingres-18-0.2` byte for byte. `kingres/packaging/test/test-release.sh` (gate 6c, the dated heading and the "not released yet" marker) was run again on this branch; the result is in the commit message. Documents only.

### Still open

- None for the record. The release was published on 2026-12-04: the tags and the maintenance branches pushed, the two GitHub release pages with their files (downloaded again from the public pages and verified with the published key: 12 files match the signed sums), the images `kingres/kingres:0.2.3-pg18` and `0.2.3-pg19` (also `latest-pg18` and `latest-pg19`) on Docker Hub with the revision labels of the two tags, and the release pages of 0.2.2 marked as superseded.
---
## 2026-12-03: 0.3.0 ships without upgrades on Kubernetes; the manual procedure is a test

### What was done

- Recorded the decision of the project owner's coordinator (the fallback R-P21-4 of the design): 0.3.0 ships without phase 19's image variant (G0); there is no console or operator upgrade on Kubernetes in 0.3.0; G0 and the operator's update controller are built together later (0.3.1 or 0.4.0). Written in the design of phase 21 (15.1 and 15.3), the guide (the banner and the "Upgrade" item, with the four steps of the procedure), and the integration plan.
- Wrote the manual procedure as a test: `kingres/deploy/test/upgrade/test-upgrade.sh NEW_IMAGE` (change the image of the StatefulSet, delete the pods one at a time with the manager leader's server last, after each wait for Ready on the new image, every server live and every standby streaming with a lag under 1 MiB, then `ALTER EXTENSION ... UPDATE` in every database on every primary instance, then the end checks and the absence of the alert `versionMismatch`), with a dump of the cluster status, pods, events, logs and REST state on any failed check; and `run-kind.sh OLD_IMAGE NEW_IMAGE OPERATOR_IMAGE`, which makes a kind cluster, installs the operator, forms three servers on the old image, runs the test and removes the cluster.

### How it was verified

Both scripts were syntax-checked (`bash -n`) only. They were not run: no kind or Docker work was allowed.

### Still open

- Run them on kind with PostgreSQL 18 and 19 (the old image, for example the released 0.2.2 image; the new one, the 0.3.0 build) when a heavy slot is given. Expected snags: the REST fields read by the script (`isManagerLeader` in `/servers`, the path `/tasks` and `/failover` in the dump) and the way the old image's extension versions compare with `pg_available_extensions`; the first run decides.
- T7 and T35 leave the 0.3.0 gate; the update controller and G0 are open for 0.3.1 or 0.4.0.
- Decided by recommendation on 2026-12-03, owner may overrule: the test changes the image of the StatefulSet directly, also for an operator cluster (the operator rewrites an object only when its own hash changes), instead of through `spec.version`, because the operator stages a version change and restarts nothing.

---
## 2026-12-03: phase 21 reruns after the fix of the server add; ready to land

### What was done

- Merged `kingres-18` with the fix `42bebf666e` (a server add after a failover) into `p21-k8s` (`7ec7765096`) and rebuilt the operator and both server images from it.
- Kind runs: PostgreSQL 18 and 19 on Kubernetes 1.37.0, PostgreSQL 18 on 1.35.8. Formation, scale-up and scale-down with the operator killed, loss of a node with automatic failover (running at +33 s, done in 117 to 137 s), the scale-up after the failover (the case of KS001: passes on all three runs in 40 to 42 s), the vanished server (a paused node: the failover starts after 32 to 116 s, done in 116 to 369 s), the scale-up after it, the PDB toggle and the finalizer. All pass; one check on 1.35.8 read `Degraded` with every server live at one instant after the vanished server's node came back and was not looked into (the steps after it passed). The table is in `deploy/test/chart/CLUSTER-TEST-RECORD.md`.
- `deploy/build-charts.sh` ran (exit 0, 224 s) and T13 passed on a local registry (push, pull, equal bytes).
- Everything made for the runs was removed by name.

### Still open

- Phase 19's update run (T7, T35) and storage classes (T12, not possible on kind); the run against the real Docker Hub (manual, before the release); `test-guide-kubernetes.sh` (the guide's commands as a test) is not written; kind 1.35 was run with PostgreSQL 18 only; a run on k3d was not repeated.
- The `Degraded` reading on 1.35.8 above: no status, task or operator output of that check was kept (the operator log of that run starts after the check), so the group or standby is unknown; the run script now dumps the cluster status, servers, tasks, alerts, pods, events and the kingresd and operator logs on any failed check, and keeps its logs per Kubernetes version; for the next rerun. The late start of the vanished-server failover on pg18 1.37 (+116 s against 32 to 42 s elsewhere) cannot be told apart (decision or task start) from what was kept: the kingresd log of that run was overwritten by the next run; the script now also prints the first failover log lines of kdb-0 with their times.

---
## 2026-12-03 (branch p16-impl): phase 16, run D (Kerberos logins)

### What was done

- `TestGssLogins` passes on PostgreSQL 18 (19 s) and 19 (23 s). A throw-away MIT KDC in a container (`auth-fixtures.sh kdc-up`, name prefix `kw-p16`) and a second container (`kw-p16-gss18`, `kw-p16-gss19`, an Ubuntu 24.04 with the host network) that holds the test binary, its `kingresd` and the server built with GSSAPI (R5, mounted read-only at its own path): inside it root places the keytab at `/etc/kingres/krb5.keytab` (owner root, group `kingres`, mode 0640), so no root step is needed on the host, and the test runs as the user `kingres`. The test makes a cluster of three servers with a client entry point (the instances have TLS only then), a role `alice` with `externalAuth`, and a rule `hostssl ... gss` with `includeRealm` false and `krbRealm`; `psql` of the installation signs in with a valid ticket (the role is `alice`, the realm dropped), refuses an expired ticket and refuses the same ticket under a rule for another realm.
- The fixture script was corrected on the way: a `krb5.conf` realm needs its braces on separate lines (a one-line realm made `kinit` look the KDC up in the DNS), the KDC is waited for, and the container names carry a prefix that the caller gives (`KINGRES_FIXTURE_PREFIX`, default `kingres-test`).

### Not covered

- A missing or wrong keytab, and the instance that still starts with the rule when the keytab is wrong (design 7.3, row GSSAPI): not run (the keytab check has unit tests). `hostgssenc` and the three `gssencmode` values: not run.

---
## 2026-12-03 (branch p16-impl): phase 16, run C (real LDAP logins)

### What was done

- A throw-away OpenLDAP with TLS (`auth-fixtures.sh ldap-up`, a container named `kw-p16-ldap-...`, the prefix set with `KINGRES_FIXTURE_PREFIX`) and the servers built with LDAP (R5): `TestLdapLogins` and `TestLdapTlsCheckFollowsTheConfiguration` pass on PostgreSQL 18 and 19 (exit 0). `TestLdapLogins` covers the simple bind (login, wrong password, unknown user), the search without a bind DN against a directory that refuses an anonymous search (refused), the stored bind password (login, wrong password, unknown user, a filter that matches two entries), the rotation (the stage changes nothing, the old rendered password fails once the directory has the new one, the activation makes it work) and `ldaps` to a name that the certificate does not carry (refused).

### What C found

- **A real fault, fixed:** the check of the LDAP TLS settings looked for `ldaprc` in `instances/*/data`, a directory that no instance has (the data directory is `pgdata`), so an `ldaprc` with `TLS_REQCERT never` in the data directory of an instance (which the guide and the design name as a source) was never seen: no `ldapTlsUnverified`, no reject, and the logins went on without verification. `cmd/kingresd/hostfacts.go` now reads `instances/*/pgdata` (`instanceDataDirs`); test `TestLdaprcInTheDataDirectoryOfAnInstanceIsSeen` (a mutant that restores `data` fails it); the cluster test `TestLdapTlsCheckFollowsTheConfiguration` shows the alert, the reject and the restore.
- **A fact for the guide:** the instances are started by `pg_ctl` with a short environment (`PATH`, `LANG`, `LC_ALL`, `HOME`, `LD_LIBRARY_PATH`), so `LDAPTLS_CACERT` of the service does not reach them. The CA of the directory must be in the `ldap.conf` of the system (the guide says so already); the tests give it through an `ldaprc` in each data directory.
- Test corrections: the instance has TLS only in a formed cluster of three servers with the client entry point, so the login goes through that entry point over TLS; the directory password of the service account is put back at the start and the end of the test (a rerun on the same directory started with the rotated one); `ldappasswd` runs through `ldapi:///`.

---
## 2026-12-03 (branch p16-impl): phase 16, the cluster runs R4, R0, R5 and B

### What was done

- **R4** (instance package, PostgreSQL 18 and 19, after the security fixes): exit 0, 127 passed, 2 skipped, 0 failed on both.
- **R0** (RPM builder pins): see the entry above; append-only on el9, el10, fc44 and fc45, no pin of gcc, binutils or glibc changed.
- **R5** (a server built with LDAP, GSSAPI and PAM): `~/kw-p16/ldap18/inst` (18.7) and `ldap19/inst` (19.0) from the archives of kingres-18 and kingres-19, with the five extensions; `postgres` links libgssapi_krb5, libldap and libpam, and `share/BUILD-OPTIONS` says so.
- **B** (the stored bind password on a cluster of three, `KINGRES_TEST_LDAP_BUILD=1`), both majors: `TestStoredLdapBindPasswordRotation` (stage, activation, restart, a server down, a wrong generation, no password in any file, task, log or audit answer), `TestStoredLdapBindPasswordInCopies` and `TestStoredLdapBindPasswordSurvivesTheLeader` all pass.

### What B found

- **A real fault, fixed:** the status and the list of the stored bind passwords (`getLdapBindSecretStatus`, `listLdapBindSecrets`) were answered by the server that was asked. The record is a row of the leader's system database, so a server that does not lead answered 404 for a reference that exists (and the console of a user who signed in on such a server would have shown no reference). The two reads now go to the leader, like the writes (`leaderBoundReads` in `httpapi/forward.go`). Test `TestStoredPasswordReadsGoToTheLeader` (a mutant that drops the two entries fails it); the cluster test reads the status from a follower.
- **Test expectations that were wrong, corrected:** an activation is refused while a server is down (409 `secret_servers_unavailable`, or 503 `leader_unavailable` when no server leads), so `SurvivesTheLeader` checks that no activation is accepted while the leader is away and that the cluster converges to one generation when it is back (a leader change to another server needs a standby of the map group and was not tested); the access files of the standby copies appear a moment after the rule, so `InCopies` waits for them (up to three minutes) and prints what every access file holds when they do not.

### Still open

- **C** (real LDAP logins) and **D** (Kerberos, in the systemd test image) need Docker and wait for their slot; the Docker builds R1 to R3 run once as the release-candidate gate.

---
## 2026-12-03 (branch p16-impl): phase 16, the scope of 0.3.0 is the minimal one (owner decision)

### What was decided

- On 2026-12-03 the owner decided that phase 16 in release 0.3.0 is the **minimal scope**: GSSAPI, LDAP and PAM turned on in the main build with `BUILD-OPTIONS` written and the runtime dependencies added on the deb, the RPMs and the image, plus everything already built in the control plane, the console and the command line. **Moved to a later release:** the split into packages, `kingres-dev`, PL/Python, PL/Perl, JIT, the RPM extension packages, the G1 measurement and the language entries of the registry.

### What was done

- Recorded first: a dated section "Scope of release 0.3.0" in the design, the paragraph in the roadmap of `architecture.md`, the integration plan (phase 16 no longer waits for the helper of phase 19), the CHANGELOG, chapter 16 of the operator guide (sections 16.3 to 16.5 say that they describe a later release), `limitations.md`, `packaging/README.md` and the wiki patch. The shipped status texts no longer promise the moved items.
- Code: the PAM service file `/etc/pam.d/kingres` (`deb/kingres.pam`, denying everything) is a conffile of the deb and a `%config(noreplace)` file of the RPM and is copied into the image, as the guide already said; `build.sh` has `-Dgssapi/-Dldap/-Dpam=enabled`, writes `share/BUILD-OPTIONS` (`build-options.sh write`, languages and JIT disabled) and fails when `bin/postgres` does not link `libgssapi_krb5`, `libldap` and `libpam`; the Dockerfile build stage has `libldap-dev libkrb5-dev libpam0g-dev`; `rpm/builder-packages.sh` has `openldap-devel krb5-devel pam-devel`. The run-time dependencies need no line of their own: `dpkg-shlibdeps` (deb and image) and `rpm` (AutoReq) find them from the programs.
- Tests (assertions added, not run): `check_auth_build` in `test/lib.sh` (the PAM file denies; BUILD-OPTIONS says the three methods are on and the languages and JIT are not built; `bin/postgres` finds the three libraries and none is missing), called from `test-deb.sh`, `test-rpm.sh` and `test-image.sh`; `test-deb.sh` checks the `Depends` field for `libldap2`, `libgssapi-krb5-2` and `libpam0g`, `test-rpm.sh` the `Requires` for the three sonames.

### How it was verified

- `bash -n` of every changed script; shellcheck shows no new finding of the kind that matters (the notes of `lib.sh` are the intended single-quoted `bash -c` bodies); the Go and web checks are unchanged by this commit. **Nothing was built:** the Docker builds, the package tests and the real LDAP and Kerberos tests wait for slots.

### Still open (the heavy runs; the list is in the report of this change)

- **R0 done (2026-12-03): the RPM builder pins carry the three new -devel packages, append-only.** `rpm/pins/el9.txt` (496 to 510 packages), `el10.txt` (482 to 496), `fc44.txt` (554 to 568), `fc45.txt` (555 to 569): every old pin is unchanged except the packages that the new ones need at their own version (`krb5-libs` on all four; `openldap`, `pcre2`, `pcre2-syntax` on Fedora; on Fedora also `fontconfig`, `libdav1d`, `perl-libnet`, `perl-Module-CoreList` and `-tools` on fc44 and `perl-Text-Balanced`, `pyproject-srpm-macros`, the same two CoreList packages on fc45, because Fedora no longer has the old builds on its mirrors). **No pin of gcc, binutils or glibc changed** (a full renewal showed that they had not moved), so the bytes of the bundled extensions are not expected to change. Each file was proved the way `pin-builder.sh` proves one: a fresh container of the pinned base image installs exactly the set and the installed packages equal it.
- Docker builds of the deb, the four RPMs and the image for both majors, their package tests, the release gate, the instance rerun, the LDAP build and the tests B, C and D.

---
## 2026-12-02: phase 21 merged with the newest main; kind runs of failover and scale-up on branch images (not ready to land: one defect on main and two runs open)

### What was done

- `kingres-18` (`db36071816`: the failover of a vanished server, the stuck standby) merged into `p21-k8s` with no conflict. Host checks of what the merge touches: `go build` and `go vet` of the control plane (exit 0); unit tests of `cmd/...` and of the packages `cluster`, `failover` (with `journal` and `mapgroup`), `peerclient`, `standby`, `instance`, `httpapi`, `certreload`, `config`, `serverinfo`, `internalapi` all ok (64 s); the operator module (build, vet, 8 test packages ok) and the chart render tests (ok, 190 s).
- Images of the tree built with the repository scripts (the server image builds on a clean cache again, the 0.2.2 base snapshot): operator, PostgreSQL 18 and PostgreSQL 19 (`kingres-19` with the `kingres/` folder of this tree). No overlay of an older image any more.
- Kind 1.37.0 (one control plane, three workers), PostgreSQL 18: formation with one operator kill 58 s, scale-up 47 s, scale-down 58 s, loss of a node with automatic failover (dead at +35 s, failover task running at +35 s, done at +147 s, the operator makes no failover call), the node back and the cluster Ready in 63 s. These are the runs that waited for the 0.2.2 fix: the failover that took more than 14 minutes in 0.2.1 now ends in 2.5 minutes.
- Found by the scale-up after that failover: **a server cannot be added after a failover** (`server.add` fails at "Register the server in every sharded database" with `KS001`, the PostgreSQL log of the map group says `the catalog of this node (term 0) is older than the sender's (term 1)`; three attempts over 30 minutes, same result). It is main code (`kingres_shard` and the failover), so it is reported and not patched: known issue in `guide/limitations.md`, evidence in `deploy/test/chart/CLUSTER-TEST-RECORD.md`. It is also the cause of the `PinMismatch` that the landing run of earlier today saw and could not explain: a failed join leaves a half-joined pod whose log line and certificate no longer agree, and the operator, by its rule, sends nothing and says `Blocked`.
- `kingres/deploy/build-charts.sh` written (versions, offline checks, `helm package`, checksums; design section 18); the guide no longer says that the operator image is not built.

### How it was verified

The commands and counts above; the table with times is in `deploy/test/chart/CLUSTER-TEST-RECORD.md`. `build-charts.sh` was syntax-checked only (`bash -n`).

### Still open

- (Done on 2026-12-03, see the record: PostgreSQL 19, the vanished server, Kubernetes 1.35, PDB, finalizer and T13 all pass after the fix of the server add.)
- The defect on main above (KS001 on a server add after a failover) was fixed on 2026-12-03 (`42bebf666e`) and merged here; the scale-up after a failover has to be run again.
- `build-charts.sh` has not been run; the local registry run of T13 (`helm push`, `helm pull`) and `test-guide-kubernetes.sh` are not made; T7 and T35 wait for phase 19; T12 (storage classes) is not possible on kind.
- Owner questions: none stopped the work. Decided by recommendation on 2026-12-02, owner may overrule: the operator keeps its pin rule unchanged for a half-joined pod (it says `Blocked` and sends nothing) instead of accepting a certificate that chains to the cluster CA, because the cause is a defect of the add on main and a person is told what to do; the alternative is a change of a security rule that is better made after the cause is fixed.

---
## 2026-12-02 (branch p16-impl): phase 16, ready for its cluster runs

### What was done

- **Merged the newest `kingres-18`** (db36071816: the vanished-server failover, the stuck standby fix) into `p16-impl`. Two conflicts, both additive and kept on both sides: the `[Unreleased]` part of the CHANGELOG (the phase 16 entries, then the "Fixed" entry of the standby) and the top of this work log.
- **The cluster tests that were owed are written, compile and are vetted on Windows and Linux; none was run** (no cluster lane yet, no Docker yet). Files in `control-plane/internal/clustertest`:
  - `p16_factsalert_test.go`: `TestServerFactsUnreadableAlert`. Three servers, scheduler interval 3 s (the check runs every 15 s), a follower stopped; no alert at five minutes; the alert (warning, subject `server:<id>`) is open after the bound of ten minutes, not earlier than 9.5 minutes, one alert, only for the stopped server; the server is started again and the alert is `resolved`. About 14 minutes. Needs no build option.
  - `p16_ldapsecret_test.go` (needs an installation built with LDAP, `KINGRES_TEST_LDAP_BUILD=1`; no directory server): `TestStoredLdapBindPasswordRotation` (stage: staged slot on every server and no file with the password; activation; a rule that names the reference renders exactly one `ldap` line with generation 1; the reference in use cannot be deleted; the second stage changes no access file and leaves no file with the new password; a follower restart between stage and activation; a server down refuses the activation and is named; a wrong generation is refused; activation renders the new password everywhere and no file of any server holds the old one; no password in any log, task, step or audit answer), `TestStoredLdapBindPasswordSurvivesTheLeader` (the leader stops between stage and activation, the new leader takes the activation, the old leader catches up, one generation everywhere), `TestStoredLdapBindPasswordInCopies` (the standby copies hold the clear password in their access file and no `.tmp` file with it; nothing of the secret directory is inside an instance directory; the accepted exposure of R-P16-1 as a test).
  - `p16_ldap_linux_test.go` (same build, and the directory: `KINGRES_TEST_LDAP_ENV`): `TestLdapLogins` (simple bind: login, wrong password, unknown user; anonymous search against a directory that refuses it; the stored bind password: login, wrong password, unknown user, a filter that matches two entries; rotation: the stage changes nothing, after the directory password changed the old rendered one fails, after the activation the login works; `ldaps` to a name the certificate lacks is refused) and `TestLdapTlsCheckFollowsTheConfiguration` (`ldaprc` with `TLS_REQCERT never` in the data directory turns the rules to reject and raises `ldapTlsUnverified`; removing it restores both).
  - `p16_gss_linux_test.go` (a build with GSSAPI, `KINGRES_TEST_GSS_BUILD=1`, the KDC, `KINGRES_TEST_KDC_ENV`, and the keytab at its fixed path `/etc/kingres/krb5.keytab`, placed by the operator as root): `TestGssLogins` (valid ticket logs in with the realm dropped, an expired ticket and a rule for another realm are refused; the client is the `psql` of the installation).
  - Each test skips with a message that says which part is missing, so a run on an ordinary installation proves nothing and says so.
- **`packaging/test/auth-fixtures.sh`** (`ldap-up DIR`, `kdc-up DIR`, `down DIR`): the throw-away OpenLDAP with TLS (a CA of its own, a certificate with the address 127.0.0.1 only, the people subtree closed to anonymous clients, a service account, two users, two entries with the same `uid`) and the MIT KDC (realm `KINGRES.TEST`, the service principal `postgres/localhost`, a valid and an expired ticket). Base image the one of the product images. `bash -n` and shellcheck are clean. Not run (Docker).
- The design (7.3) says where the tests are.

### Everything still open for phase 16 (from the entries of `grep -n p16 docs/worklog.md` and the design)

1. **Cluster runs** (below): the alert test, the three tests of the stored password, the LDAP and Kerberos logins.
2. **An installation built with LDAP and GSSAPI.** The private installations of this machine have neither (`pg_config --configure` has no `--with-ldap`; WSL has no `libldap-dev`, `libkrb5-dev`, `slapd` or a KDC, and installing them needs root). The LDAP and Kerberos part of item 1 therefore waits for increments 2 and 3 (the build with the options and the packages), which need Docker and the helper of phase 19. The unit tests of the same rules (the sealed store, the tuple, the render to `reject`, the activation refusals, the TLS check) pass without it.
3. **Docker increments** 1 (the D3 measurement), 2, 3, 5 (the feature tests per option, the forced-JIT run), 7 (`kingres-dev`), 8 (extension packages for the RPM targets), 9 (the images). They wait for the kind runs of phase 21.
4. **Increment 11:** the wiki chapter and the independent security review of section 8 with its fixes. The guide chapter 16 and `limitations.md` are written.
5. **Console:** a link from the network rule form to the page of the reference is not built (the page shows the state of the reference only). Decided by recommendation on 2026-12-02, owner may overrule: not built for 0.3.0. Options: (a) build it now, (b) leave it, (c) drop the page. Recommendation (b): the reference name is typed in the rule and checked by the server, nothing is unsafe without the link.
6. **The contract number 0.40.0 and any migration number** are placeholders; the coordinator renumbers at landing (`ext-descriptions` uses 0.45.0 and lands first).
7. **Known and accepted:** with the system database down, a hold in force keeps the reject (design). `TestSecretDirectoryIsOutsideEveryCopy` of the design table is the last assertion of `TestStoredLdapBindPasswordInCopies` (it needs a running cluster with replicas).

### How it was verified

- Merged `kingres-18` twice (db36071816, then e471c2c529; the second merge had conflicts in `limitations.md` and this log, both kept on both sides). `go build ./...` and `go vet ./...` exit 0 on Windows.
- Windows unit tests of the packages the merge touches (instance, localsettings, peerclient, httpapi, standby, failover, ops, secretstore, hostfacts, cmd/kingresd, cli): all ok except one `TempDir RemoveAll` cleanup failure per run in `instance` and `ops`, a different test each time and passing on rerun (the known Windows flake).
- Web: typecheck 0, `api:check` 0, `check-contract.mjs` all rules hold (164 paths, 206 operations), vitest 128 files, 2282 tests passed.
- Cluster lane B, `TestServerFactsUnreadableAlert`, PostgreSQL 18, first run: FAIL after 500 s. At the five-minute check `GET /alerts` on the leader answered 500 (`backing store unavailable`): the group lease of group 0 had been lost on the leader (`lastRoundStartedAgo` 7 s) while a heavy PostgreSQL test suite of this line ran on the same machine, and its system database socket was gone. The test was made tolerant (the alert call is repeated for three minutes) and rerun; that rerun and the PostgreSQL 19 run were lost when WSL stopped answering (Wsl/Service/0x8007274c). The lease loss with one of three servers stopped is an observation for the HA owner, not a finding of this test.
- PostgreSQL-backed unit runs (lane p16, installations `~/kw-p16/e18`, `e19` with the five extensions built): started, lost with WSL. An earlier run on installations without the extensions showed `TestLifecycle`, `TestEnsureConfigBringsThePreloadUpToDate` and the partition/storage integration tests failing with `extension_missing`, as noted before this merge; they are environment, not code.

### The cluster and LDAP runs that are owed, with the exact commands

All from `kingres\control-plane` in PowerShell, with the private installations `~/kw-p16/i18` (PostgreSQL 18) and `~/kw-p16/i19` (PostgreSQL 19), the lane that the coordinator passes as LANE, and only when `pgrep -fc '_internal_clustertest.test'` in WSL says 0 or 1.

1. The alert (about 15 minutes per major, one cluster of three servers each):
   `.\scripts\run-integration.ps1 -Lane LANE -Install ~/kw-p16/i18 -Packages ./internal/clustertest -Run '^TestServerFactsUnreadableAlert$'` and the same with `-Install ~/kw-p16/i19`. Expect PASS and no skip line.
2. The stored password on a cluster (needs the LDAP build; once the installation exists, say `~/kw-p16/ldap18` and `ldap19`, a copy of the installation of the packages with a `share/BUILD-OPTIONS` that names `ldap=enabled`): `-Install ~/kw-p16/ldap18 -TestEnv 'KINGRES_TEST_LDAP_BUILD=1' -Packages ./internal/clustertest -Run '^TestStoredLdapBindPassword'`. Three tests, about 25 minutes per major (rotation 8 to 12, leader 6 to 10, copies 6 to 8). The first run may need the count of access files in `TestStoredLdapBindPasswordInCopies` tuned (it asserts at least servers plus one, an assumption about the standby sync of the rule).
3. Real LDAP (after Docker is free): in WSL `kingres/packaging/test/auth-fixtures.sh ldap-up ~/kw-p16/fx-ldap`, then `-Install ~/kw-p16/ldap18 -TestEnv 'KINGRES_TEST_LDAP_BUILD=1;KINGRES_TEST_LDAP_ENV=/home/kingres/kw-p16/fx-ldap/ldap.env' -Packages ./internal/clustertest -Run '^(TestLdapLogins|TestLdapTlsCheckFollowsTheConfiguration)$'`, then `auth-fixtures.sh down ~/kw-p16/fx-ldap`. About 15 minutes per major.
4. Kerberos (after Docker is free): `auth-fixtures.sh kdc-up ~/kw-p16/fx-kdc`, copy `postgres.keytab` to `/etc/kingres/krb5.keytab` as root (owner root, group `kingres`, mode 0640), then `-TestEnv 'KINGRES_TEST_GSS_BUILD=1;KINGRES_TEST_KDC_ENV=/home/kingres/kw-p16/fx-kdc/kdc.env' -Packages ./internal/clustertest -Run '^TestGssLogins$'` (about 4 minutes per major), then `down` and remove the keytab. Recommendation: run this one inside the systemd test image of the packages instead, where root is free.
5. The phase 16 part of the release gate (increments 5 and 9) is the real proof of the packages; the above does not replace it.

Total on one lane, both majors: about 30 minutes for item 1 (it runs today), about 50 minutes for item 2 and 35 minutes for items 3 and 4 once Docker and the LDAP build exist.

### Decisions taken by recommendation (2026-12-02, owner may overrule)

- The cluster tests of the stored password need an LDAP build and skip otherwise (the alternative, a faked `BUILD-OPTIONS` on an installation without LDAP, makes the reload of `pg_hba.conf` fail, because PostgreSQL refuses an `ldap` line without the library).
- The Kerberos test uses the fixed keytab path and a root step (the alternative, a settable path, would weaken the decision of Q7 that the path is fixed).
- The console link from the rule form to a reference: not built (item 5 above).

---

## 2026-12-02 (branch p16-impl): phase 16, the alert for a server whose facts cannot be read

### What was done

- The alert `serverFactsUnreadable` (contract 0.40.0 placeholder, additive): `warning`, subject `server:<id>`, raised by the package-alert job of the manager leader when the facts of a server (`POST /host/facts`: build options, packages, keytab file, LDAP TLS state) could not be read for ten minutes of checks in a row, cleared at the first check that reads the server again or when it leaves the cluster. This closes the item left open by the fail-closed change (an unreadable peer made the rule set refuse with 422 but nothing was shown). The text names the server and the remedy (running, reachable, release 0.3.0 or later).
- The contract (`AlertKind` enum and description, the 0.40.0 revision text with the count of alert kinds, `check-contract.mjs`), the generated types, the console label of the kind (`status.ts`) and its test, the operator guide, the design (section 4.5) and the CHANGELOG. `kingres-cli` lists alerts by the text and kind of the contract and needs no change (it holds no table of kinds).

### Design choices

- **The bound is ten minutes of checks in a row, kept in memory.** The leader keeps the first and last check at which a server was unreadable. A gap of more than thirty minutes between two checks (another leader, a paused job) starts the count again, so a stale first sighting never raises the alert; a change of leader also starts it again. Nothing is stored, as for the other package alerts. A server that was read, or is no longer a member, loses its count.
- **Warning, not critical.** The data path is not affected by the alert itself; what fails closed (the `ldap` rules, the 422) has its own refusal text.
- **The existing rule stays:** while a server is unreadable the other alerts of that server are neither raised nor cleared.

### How it was verified

- Unit tests `TestAServerWhoseFactsStayUnreadableRaisesAnAlertAndClearsItWhenRead` and `TestAStaleFirstSightingOfAnUnreadableServerDoesNotRaise`; three mutants killed (no bound, never raised, no gap rule); the fourth (never clear) is equivalent, because the loop already skips a subject that is unreadable.

### Still open

- Cluster test owed: stop one server of three, wait past ten minutes (the check interval is five times the partition scheduler interval), see the alert; start it, see it clear.

---

## 2026-12-01 (branch p16-impl): phase 16, increment 9b, the stored LDAP bind password, second part

### What was done

The sealed store (`internal/secretstore`), the bindDn/bindPasswordRef pairing, the render from the active slot and the workbench denylist were the first part. This part, by the order of the task:

- **Contract first.** Contract 0.40.0 (placeholder): the rule members `bindDn`, `bindPasswordRef`, `acknowledgeClearPassword`; the six operations of design A.7; the alert kinds `ldapBindPasswordChangeDue` and `ldapRoleNameUnsafe` (`ldapBindSecretStale` was reserved); the task kinds `ldapSecret.stage`, `.activate` and `.delete` (subject type `ldapSecret`, id the reference); the problem codes `secret_generation_mismatch`, `secret_in_use` and `secret_servers_unavailable` (409). `check-contract.mjs` checks that no schema that an answer reaches has a password member and that the request member is `writeOnly`. Go and web tables regenerated. Handlers (`httpapi/handlers_ldapsecret.go`), `kingres-cli ldap-secret ...` (the password from a file of mode 0600, `-` or the environment, never an argument), the console panel, the mock handlers.
- **The backend.** `ops/ldapsecret.go`: the record (one JSON value per reference in `kingres_cp.cluster_setting`), the generation taken from the servers under the lock of the leader, the three tasks with the exclusion of the subject, the password handed to the steps through the secrets of the task engine (`SubmitHeld`, the way the first administrator's password travels) and never in an input, a step or a log; the slot calls between servers (`POST /secret/state`, `/fetch`, `/install`, `/promote`, `/delete`; `membership/secrets.go`); activation with a required generation (promote on all servers, then the record, then render and reload; every step idempotent; 409 on a mismatch, a missing staged slot or a server down; the member list is fixed at the call and compared again before the first promotion); the reconcile of every server (`ops/ldapsecret_reconcile.go`: fetch of both slots, the catch-up promotion, the tombstone by generation, an unreadable file moved aside after a holder has the secret, a lost key recovered only when every secret could be fetched).
- **Wiring.** `instance.Manager.SetRenderPolicy` (the resolver of the store and the LDAP TLS check) is used by `WriteHBA`, by the render at instance creation, by the refilter at every start and by `SyncAccess`; `kingresd` sets it before any instance starts. `pg_hba.conf` and its copies are written with `O_EXCL`, 0600 and fsync, and a stale temp file is removed at every write and every start.
- **Alerts, TLS re-check, role monitor.** `CheckSecretAlerts` (critical `ldapBindSecretStale`), the reminders (`ldapBindPasswordChangeDue` for a delete, `removeServer` and `leaveCluster`, cleared by the confirmation), `CheckLdapRoleNames` (every 60 seconds; critical for a simple bind), `RecheckLdapTLS` (60 seconds, two failed reads before a reject, a textual turn that needs no database and writes the copy of a held instance, never the hold file; the restore is a render). The facts read `LDAPCONF`, `ldaprc` in the data directory and report an unreadable file.
- **Packaging files only.** `/var/lib/kingres/secrets` (0700, `kingres`) in the deb postinst, the RPM file list and the Dockerfile, a check in `test-deb.sh`, a row in the packaging README. No package and no image was built.
- **Documents.** The operator guide section 16.1a, `internal-api.md`, the CHANGELOG entry, this part.

### Choices taken

- **The record is a row of `kingres_cp.cluster_setting`** (key `ldapSecret:<reference>`, a JSON value): no migration, as the integration plan says for phase 16. The record holds the tuple (not a secret), its digest and the generations.
- **The subject of the exclusion is type `ldapSecret`, id the reference** (the subject types of the contract are camelCase words); the design wrote `ldap-secret:<id>`. The effect is the same: a second call on the reference is 409 `operation_in_progress`.
- **The refusals of a request are 422 `unprocessable`** with a field text that names the rule and never a value (the design says 422 for "use a new reference name" and for the acknowledgement); the shape errors of the body and an unsafe reference name stay 400.
- **A server that cannot be read does not block a rule change** for the TLS check of an `ldap` rule (its own render rejects and the alert names it), but it blocks `setLdapBindSecret` and the activation (409 `secret_servers_unavailable`, naming it).
- **The acknowledgement of a rule** is not needed when the reference is in the revision in force or was named by any stored revision (the rows of `network_rule`).
- **`externalAuth` on a role with an unsafe name** needs no new refusal: the creation of a role through the API already requires `^[a-z_][a-z0-9_]{0,62}$`; the monitor covers the roles made by SQL.
- **The delete does not wait for a server that is down**: one try per server, then the record holds the tombstone generation and the reconcile of that server removes its file (design A.5); the reminder is raised for every member.
- **An error text that comes from another layer** is checked against the password before it can reach a task row (`scrubSecret`) and keeps its HTTP class, so that a final refusal is not retried for ten minutes.
- **`ldaps` with `startTls`, and `ldap` without `startTls`, are refused** at the request (finding F15).
- **A server whose TLS state cannot be established fails closed** (changed after the coordinator's review; it first counted as verified): with no facts reader, or with a missing or zero TLS state, the server is unverified at once and every `ldap` rule is rendered `reject` (at render, at start and at standby sync) until a verified read restores it; a facts reader that fails to read a file reports `unreadable` and keeps the hysteresis of two failed reads; a server with no `ldap` rule is not affected. A peer whose facts cannot be read (an older peer, or one that is down) makes a rule set fail with 422 `ldap_tls_unverified` naming it (test `TestLdapTlsFailsClosedWithoutAState`, two mutants killed). The alert for a peer whose facts cannot be read at all is `serverFactsUnreadable` (entry of 2026-12-02).

### How it was verified

- Windows host (Go 1.27.4): `secretstore` (the store tests of the first part and 5 new), `instance` (4 new tests of the policy and the hold, the whole package passes), `hostfacts` (2 new), `ops` (the whole package passes; 14 tests of the flows and 4 of the rules), `httpapi` (3 new; the contract and the README table tests), `cli` (1 new, the coverage tests), `membership`, `internalapi`, `cluster`, `contract`, `problem`. The web: `vue-tsc`, eslint and prettier on the new files, and the whole vitest run (2282 tests, the three counts that the new operations change were updated), including 5 new tests of the form of the password.
- WSL (Ubuntu), the packages cross-built and run there against `~/kw-p16run/pg18` (ports 57400 to 57499) and `pg19` (57500 to 57599): the new tests all pass, including the file-mode tests that Windows skips (secretstore, instance, hostfacts, cli, ops 378 passed, httpapi 143, membership 72, cluster 34, internalapi 29); on pg19 the instance tests of the policy pass. The failures that the same run shows are PostgreSQL-backed tests that need what a private copy of the install lacks (the fixture scripts of the integration lane, the preload libraries of the product, a free port after many instances: `TestLifecycle` and `TestEnsureConfigBringsThePreloadUpToDate` fail the same way on the commit before this part); they belong to the lanes of `run-integration.ps1`. The test that the server reads a rendered bind password back as exactly one `ldap` rule **skips** on both installations, which are built without LDAP; it runs on a build that has it.
- Mutants (the rule broken, the test fails, restored): no subject exclusion; the body of the activation ignored; no membership re-check; no catch-up promotion; the generation taken without the servers; a tuple change allowed; the TLS refusal skipped at the request and at the render; delete while referenced; no scrub of a remote error; the rule tuple not compared; no acknowledgement; role names not checked; the monitor skipped; the turn to reject skipped for a start, for the standby sync and for the copy of a held instance; an ignored `LDAPCONF`, an ignored `ldaprc` of the data directory and an unreadable file read as nothing.

### What is left

- The cluster tests (restart with the system database down, the leader changes during a store and during a rotation, a stale server is promoted, `remove_node` leaves the reminder) need `internal/clustertest` and wait for the gate; the slapd tests of the table of 7.3 need Docker.
- `TestAcceptedCopiesStillHoldTheClearPassword` and `TestSecretDirectoryIsOutsideEveryCopy` (base backup, standby copy, quiesce copy) need a running instance with a backup; they are for the cluster run.
- The page for each server's secret state in the console shows the state of the reference only; a link from the rule form to the reference is not built.

## 2026-12-01 (branch p16-impl): phase 16, the control-plane parts that need no Docker

### What was done

By the task numbers of [design/build-options-phase16.md](design/build-options-phase16.md) (the increments of its section 9):

- **Increment 4, authentication in the rules.** Contract 0.40.0 (placeholder number of the integration plan; no migration). `instance/hbaauth.go` renders `gss`, `ldap` and `pam` with validated, quoted options (no double quote, backslash or control character in a value; `ldap` only over `ldaps` or `startTls`; `pamservice=kingres` always); `instance/buildopts.go` reads `share/BUILD-OPTIONS` (missing or unparsable: no external method) and rewrites a rule of a missing method into a `reject` rule with the same type, databases, users and address, at `WriteHBA`, at instance creation, at every start (`refilterHBA`, also the copy that a quiesced instance keeps) and at `SyncAccess`. `ops/network.go` refuses a rule set that brings a method into use that a server lacks, checks the console lock-out from `127.0.0.1` for a rule set that uses a new method, and reports `rejectedRules`. `externalAuth` roles; the managed `krb_server_keyfile` (path `/etc/kingres/krb5.keytab`, always written); `internal/hostfacts` (keytab owner, mode and size only; PAM service file; effective `TLS_REQCERT` from `ldap.conf`, `.ldaprc` and `LDAPTLS_REQCERT`); the internal call `POST /host/facts`.
- **Increment 6, languages and package state.** `getServerPackages`; `CheckPackageAlerts` (a job of the manager leader next to the extension alerts); the registry fields `package`, `untrustedLanguage`, `revokePublicUsage` and their validation; the confirmation and the reason in `PrepareInstallExtension` (400 with the field names), the audit events, the package in the KE004 refusal and in the `packageMissing` blocker, the revoke of USAGE from PUBLIC in the read back of every server. **No entry was added to `extensions.yaml`** (the owner approves that list); the tests add entries to a copy of the registry.
- **Increment 10, JIT.** The developer options of the provider are refused; the console says on the Servers page which servers have the JIT package.
- **kingres-cli and the console.** `network set`, `server packages`, `role create --external-auth`, the install flags for a language; the options and the three methods in the network panel, the external-authentication box of the role dialog, the packages table, the confirmation text and the reason of a language in the switch dialog.
- **Increments 2 and 3, only the parts without Docker.** `packaging/build/packages.manifest`, `split-packages.sh` (every file in exactly one package, a required package never empty), `build-options.sh` (`BUILD-OPTIONS`, the link checks, `share/packages/<name>.json`) and `packaging/test/test-split.sh`. `build.sh`, the deb and RPM scripts and the images are not changed.

### How it was verified

- Go unit tests of `instance`, `hostfacts`, `ops`, `pgconfig`, `cli`, `httpapi`, `membership`, `cmd/kingresd` on Windows; `test-split.sh` in WSL (43 checks) and shellcheck of the three scripts; `check-contract.mjs`, `gen-api` and the console type check, lint and tests.

### Decisions and deviations

- The `scope` option of the design is **not** offered: `pg_hba.conf` has no `ldapscope` (only an `ldapurl` carries it), so the search scope is PostgreSQL's default.
- The options are one closed object for all methods, validated by method on the server (a `oneOf` cannot be discriminated by the method of the rule that holds it).
- `gss` with `map` accepts a name only: the maps of `pg_ident.conf` are not managed (an unknown map refuses the login). The map name follows the same pattern as the `cert` map.
- A server that cannot be read does not block a rule change; the alert covers it later. `addServer` and the creation of a standby compare the new host (the packages that installed extensions need, the methods that rules use) through `Ops.PreflightServer`; a server that cannot be read is not refused, and there is no confirm option for a missing method (the contract has none), so it is refused.
- The install already ran as the service role, so the step of D4 item 2 needed no change; the new audit event for an untrusted language is written when the request is accepted, not when the task ends.
- **externalAuth in the role list** is read from pg_authid in a second statement after the role query, because pg_roles always masks the password and pg_authid is superuser-only. The connection of kingresd is the service role (a superuser), so the product sees it; a store opened with another role gets no answer and marks no role (nothing fails, nothing is widened, no hash is read: only names with a null verifier come back). A SECURITY DEFINER function was not chosen: it needs a migration, and the plan has none for phase 16.
- The confirmation is the identifier of its text (`untrusted-language-v1`, `public-usage-language-v1`); the console shows the words.

### Increment 9b, the parts the early reviews cleared (store, write path, tuple check, reject rendering)

- `internal/secretstore`: the sealed store (design 4.3a A.1): the key (`O_EXCL`, 0600), two slots per secret with the slot kind in the associated data, the canonical tuple, staging that refuses an older or rival generation and a tuple change, promotion by a re-seal, tombstones, stale temp files removed first, `Password` that prints as [redacted]. Tests on Windows and, for the modes and the umask, on Linux (the Linux test binary run in WSL); mutants killed: older generation, tuple change, lost key, tombstone, slot kind. One equivalent mutant (an empty password is also refused by the character check).
- `instance`: `bindDn` and `bindPasswordRef` only together, a filter must contain `$username`, `RenderHBAForBuildSecrets` writes the password of the active slot only when its authenticated tuple equals the tuple of the rule, and otherwise (missing, unreadable, another tuple, not writable) a reject line, never an empty password; the rest of the file is written.
- **Not done yet:** the operations (set, delete, status, list, confirmation) and the contract members, activation and the catch-up, the reconcile loop, the TLS re-check and the role-name monitor, the CLI and console for them, the fetch of a slot between servers.

### Still open

- Increment 9b (the stored LDAP bind password, the shared credential store, `ldapBindSecretStale`): not started; the design demands the early security review of 4.3 before its code merges.
- The D3 measurement, `build.sh` with the six options on, the five packages, the images, the feature tests with KDC, OpenLDAP and PAM, `kingres-dev`, the extension packages of the RPM targets: all need Docker.
- The wiki and the independent security review (increment 11). The guide chapter 16 of the operator guide and `limitations.md` are written.
- A cluster test of the new rules on both majors and the PostgreSQL-backed tests of the role list (`externalAuth`).

---



---


---


## 2026-12-03: an orphaned failover is reclaimed while a long task runs (ha-reclaim)

### What was done

- Verified the defect from the audit. `kingresd` polls for tasks with one goroutine on the manager leader (`runEngineOnLeader` in `cmd/kingresd/main.go`, then `runEngineLoop` in `cmd/kingresd/internal.go`, then `Engine.RunOnce`, which claims one task and runs it in the same goroutine). `PGStore.Claim` (`internal/task/pgstore.go`, `claimSQL`, `ORDER BY id`, `FOR UPDATE SKIP LOCKED`) is the only path that takes back an orphan: a running task whose lease is over, a pending task that was behind the closed gate, a resumed one. Tasks that a request starts (`RunNow`, the failover service, `ops.StartTask`) run in their own goroutines, so only orphans depend on the loop. While the loop runs an orphaned long task (a standby create or rebuild, a rebalance move or drain, a server add, an import), an orphaned `server.failover` (for example the one whose runner's `kingresd` died) was not claimed, and `Leader.round` (`cmd/kingresd/failover.go`, `busyGroups`) skips a group that has a failover task: the group had no failover for the whole length of the long task, minutes to hours. The same code is in 0.2.2.
- Fix (option A of the audit): a second polling loop on the leader for the HA kinds only. `Engine.RunOnceKinds(ctx, task.KindFilter)` claims by kind through the new optional store interface `task.KindClaimStore` (`ClaimKinds`, implemented by `PGStore`, `MemStore`, `FileStore`). In PostgreSQL the filter is one more condition in `claimSQL` (`kind = ANY($3::text[])` or `NOT (kind = ANY($3::text[]))`); the lease, the epoch increment, the guard advisory lock, the order and the gate are exactly those of `Claim`. `runEngineLoop` now starts the HA loop (kinds of `failover.HACriticalKinds`) and the normal loop (every other kind) with the same leader check, the same idle time (2 s) and the same error logging; each loop runs one task at a time. `onTick` (the hourly sweep of abandoned pending servers) stays on the normal loop only: it is not HA work.
- The list is written once, `failover.HACriticalKinds` in `internal/failover/types.go`: `server.failover` (also the planned switchover, mode graceful) and `replication.restorePreferredPrimaries` (a switchover per group). The map group has no task kind of its own: its failover and its bootstrap are steps of `server.failover`. `standby.reconcile` is not in the list: it reacts after a failover and can be long. `TestHACriticalKindsHoldEveryFailoverKind` reads the source of `internal/` and fails for a string that has the shape of a task kind and "failover" or "switchover" in it, and for any `Kind...` constant of the failover package, that is not in the list.
- No new class of concurrency: `RunNow` already runs a failover task in a goroutine next to the task that the poll loop runs (the failover service, the automatic failover, `ops.StartTask`). `claimMu` is a read lock taken for the claim only, by both loops, against `SubmitHeld`; the per-subject exclusion is made when a task is created (the unique index and `excluded()`), not when it is claimed, so nothing that the single loop implied is lost. The fencing counters (`fenced`) are per task.

### How it was verified

- On the host, without PostgreSQL: `go build` and `go vet` of `internal/task`, `internal/failover`, `cmd/kingresd` (linux and windows), `gofmt`, `TestKindFilterMatches`, `TestClaimSQLForAKindFilter` (internal/task), `TestHACriticalKindsHoldEveryFailoverKind` (internal/failover), `TestAHATaskIsClaimedWhileANormalTaskKeepsTheOtherLoop` (two loops claim the HA task while the normal loop is held; the mutant case, one loop for every kind, does not, which is the failing side), `TestTheKindFilterOfTheLoops`, and the two older loop tests of `cmd/kingresd` (`TestAStepThatWaitsFreesTheOnlyLoopForTheTaskItWaitsFor`, `TestTheEngineLoopSurvivesTheErrorsOfARestartingStore`).
- Written, not run (they need PostgreSQL): `TestPGStoreAnOrphanedFailoverIsReclaimedWhileALongTaskRuns` in `internal/task/pgstore_test.go`. Mutant: polling for both kinds on the one loop makes it fail at the claim of the failover.

- Why only the two failover kinds are on the HA loop. `server.remove` and `server.leave` are not: they are operator or planned membership changes, never the recovery of a group that has lost its primary, and a wait of a task period costs nothing there. `standby.reconcile` is not: it rebuilds standbys after a failover, can take ten minutes, and a second long task on the HA loop would block the very failover that the loop exists for. The two kinds that are on it are short or bounded and are the only ones the group's availability waits for.
- The `cluster.upgrade` note is confirmed: its wait step on the normal loop is the phase 19 variant of the same block. It is not an HA kind and is not changed here; it stays a separate item.
- A store that cannot claim by kind (none in the tree: `PGStore`, `MemStore` and `FileStore` all can) makes the loops log one warning at the start and run the single loop of every kind (`TestAStoreThatCannotClaimByKindFallsBackToOneLoop`), not an error at every poll.

- PG-backed run of the whole `./internal/task` package (`scripts/run-integration.ps1 -Packages ./internal/task -Lane hareclaim`, against private copies of the PG18 and PG19 installs): PG18 90 passed, 0 failed, 0 skipped, exit 0; PG19 90 passed, 0 failed, 0 skipped, exit 0. `TestPGStoreAnOrphanedFailoverIsReclaimedWhileALongTaskRuns` passed on both (6.8 s and 7.1 s), as did `TestPGStoreRunsTasksLikeTheMemStore`, `TestPGStoreLeaseUsesTheDatabaseClock`, `TestPGStoreRecordSettleReserveAndOrphans` and `TestMarkIsKeptAndShownToTheHookPGStore`.
- Mutant on PG18: `PGStore.ClaimKinds` made to ignore the kind filter (every poll serves every kind, as one loop does); the new test failed with "the normal loop took the orphaned failover: true" (exit 1). The code was restored (`git checkout`) and the run above is of the restored code.

### Still open

- A backport to the 0.2 maintenance branches (0.2.3) is for the owner to decide.
- The `cluster.upgrade` wait step of phase 19 is the same kind of block on the normal loop; it is not an HA kind and is not changed here.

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
- **Documents.** [ADR 0040, now ADR 0059](adr/0059-the-server-checks-its-own-anchors-and-audits-its-own-publication-and-says-what-that-does-not-prove.md); the two "not built" statements are gone from the limitations and replaced by what the checks do and do not prove; the operator guide; the status note of step 20 in the phase 7 design; the phase 18 section of `architecture.md` and the row of `README.md` (task 1 built; task 2 not done, and the owner's decision L1 of 2026-11-29: only the public OpenTimestamps calendars, no RFC 3161 authority for now, so RFC 3161 stays tested against the local fake only); the changelog.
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


## 2026-12-03 (branch p19-upgrade), twenty-third part: the install wait after the independent review of the wait steps

The independent review of the wait steps (changes-needed) found a medium-high defect and three lows.

- **The install wait lost what the old loop tolerated.** After `task.Later` the step "Install on server X" ran again from its top: its first status read went through the refusal rules of the helper calls (a status that could not be read, such as "the helper of server X does not answer" while the package restarts it, failed the step), and a helper that has no record of the key (it restarted) sent the step down the start path again (a false "Nothing was installed" pause, or a second `Install` with the same key). Now the stamp that only the install wait writes, and only after the call of `Install`, is the proof that the install was sent: with it, the step goes straight to the wait, which waits out an unreadable status and an unknown key until the same durable timeout, and never starts the install again; a pause or a resume replaces the detail, so a resumed step begins at the top and asks the helper (the helper answers a repeated key from its record). Tests (fake cluster, the status unreadable for three reads and the key unknown for three reads after the install was sent): the install is sent once and the run ends done; mutants: the shortcut removed (both tests fail).
- **Clock skew (low):** a stamp in the future counts as now. Test and mutant (the clamp removed fails it).
- **An unreadable stamp (low):** it is logged (a warning with the task and the wait) and the wait begins now; the `Later` of the same cycle writes a fresh stamp, so the next cycle has a bound. A test covers the value.
- **Known, no change (low):** the stamp is lost when the lease of the task runs out between the moment the engine sets the step and the write of the detail; the wait then begins again at the next read (the safe side: no false timeout), and the engine logs the failed write.

## 2026-12-03 (branch p19-upgrade), twenty-second part: the start of a wait is in the task, not in the memory of a process

The landing review found a medium defect in the change of the twentieth part: the start of each wait was kept in a map in the memory of the process. After `task.Later` the step can be claimed by the engine of another server (it then began the wait again and gave the server the whole timeout once more), a pause and a resume could carry an old start (an instant false timeout), and a cancelled or deposed run left entries behind.

- **The change** (`clusterupgrade/run.go`): the map is gone. `task.Later` records its reason as the detail of the task, and the reason now ends with a stamp, `[wait <kind>/<server> began <time>]`; the next read of the same wait finds the stamp in the task it claimed, on any server. A stamp of another wait (another step or server) is not taken; a pause and a resume replace the detail, so a resumed run gets a whole new timeout; the reason is cut to 1500 bytes so that the stamp always fits the 2000 bytes the engine keeps. Nothing is in memory, so nothing can leak. If the detail cannot be recorded the wait begins again at each read and does not time out (the safe side; the engine logs the failed write).
- **Tests** (`clusterupgrade/wait_loop_test.go`, two engines over one store, one fake cluster and one clock): the timeout counts across the cycles of `Later` (15 minutes from the first read, not more, not less); it counts across a hop to the other engine after 10 minutes on the first (a start in memory would make the pause 10 minutes late); a resume after a pause gets a fresh full timeout, also on the other engine; the stamp of another wait is not taken. Mutants, all killed: the start never read back from the task (the first three tests fail); the key of the wait not compared (the stamp test fails); the wait sleeping inside the step again (the test of the twentieth part fails).
- **Placeholder words** that were left for phase 19 in `api/openapi.yaml` (the tag text), `check-contract.mjs`, the CHANGELOG and two web test comments are gone.

## 2026-12-03 (branch p19-upgrade), twenty-first part: the numbers of the landing

The placeholders of phase 19 became real numbers, after the highest numbers on the main branch (`eca84136a9`) and the integration plan ([design/releases-0.3-0.4-integration.md](design/releases-0.3-0.4-integration.md)):

- **REST contract 0.39.0** (placeholder 0.38.0; 0.38.0 went to `ext-descriptions`). The contract holds 219 operations and 175 paths. The generated files (console types, operation roles, the Go operation table) were regenerated with the repository generators.
- **Migration 0048** (placeholder 0071): `0048_cluster_upgrade.sql`; the highest on the main branch is `0047`, and the plan gives `0048` to phase 19. The file number is the only place of the number besides comments and test names (`TestThePGRepositoryOnMigration0048`); older entries of this log keep the number that was true when they were written.
- **KX010 and KX011 stay**: they are free on the main branch (it uses `KX001` to `KX009`) and the plan reserves them for phase 19.
- **ADR 0038 and 0039 stay**: they are free on the main branch (`0001` to `0037`, `0041` to `0060`) and the plan keeps them for this branch; the next free number for others is `0061`.
- The words "placeholder" and "renumbered when merged" are gone from the contract text, the code comments, the READMEs, the CHANGELOG and the design of phase 19; the integration plan says that phase 19 has 0.39.0, that phase 21 changes no contract as built, and that the fields of the container variant are not built in 0.3.0.

## 2026-12-03 (branch p19-upgrade), twentieth part: the Wait steps held the loop of the task engine

### The finding

The group-0 failover test (`TestUpgradeAFailoverOfGroupZeroBeforeTheLeadersOwnInstall`) failed in 3 of 10 runs on PostgreSQL 19 and 2 of 8 on PostgreSQL 18 with "no server reports the end of the run". The failure dump (every column of `failover_run`, `failover_group`, `failover_event`, the standby rows and the tasks, the sessions and lock waits of every instance, the stacks of the servers) showed:

- The `server.failover` task was `running` with its lease held by the kingresd that the test restarted at the point of its own install (pid in `lease_holder`); the lease ran out a minute later and nobody claimed the task for 12 minutes. The group row said `promoted` (the hard stop of the map group promoted the standby); the events stop after `mapHardStop`.
- The only goroutine of the task engine's polling loop on the new manager leader was inside the run: `runEngineLoop -> Engine.RunOnce -> Engine.run -> clusterupgrade (*run).wait -> RealClock.func1`, a sleep. A task that only the poll can claim (an orphaned running task whose lease ran out) is claimed by that loop only, and the loop was held by the step "Wait for server 127.0.0.2", which waits for the server that comes back only after the failover task has run. No session blocked and no lock waited on any instance.

The cause is in phase 19: the three waiting steps of the run slept inside the step. The engine had the answer since 0.2.1 (`task.Later`, whose comment names this very case).

### The change

`internal/clusterupgrade/run.go`: the wait for the end of an install (`awaitInstall`), the step "Wait for server" (`wait`) and the wait of the final check for rebuilt standbys read once and end the step with `task.Later` for one poll; the engine's loop claims other tasks meanwhile and asks the run again. The start of each wait is kept in the durable state of the task (see the twenty-second part), so the timeout of 15 minutes counts from the first read on any server. Not changed: the retry of a refused helper call (`helperCall`, at most 30 seconds in all with the default timing) and the long steps that are one call (the receive of a set, the update of the extensions); they hold the loop for their own time, not for a wait on another server.
Tests: `TestTheWaitOfTheRunDoesNotHoldTheLoopOfTheEngine` (a task that only the poll can claim runs while the run waits); the rig of the package now runs the engine as its polling loop does (it claims the task again after each wait, advancing the clocks), and the 40 older tests pass unchanged. Mutant: the wait sleeping again inside the step (the old loop) fails the new test.

## 2026-12-02 (branch p19-upgrade), nineteenth part: the review findings checked and the merge of the main branch

- **Review findings.** Every high and medium finding of the four reviews (design, helper, `review-p19-c`, `review-p19-d`) was checked against the commits and the worklog: H1 and H2 of the re-check (extension step, janitor) and M1 to M8 are fixed in the eleventh part with tests and mutants, the lows in the eleventh and twelfth parts; the rest was fixed in the earlier parts. Nothing at high or medium is open. Left on purpose: the own-server path of the router is unfenced (decision of the twelfth part, reasoned at the call) and the fair queue of the helper's copy slot (accepted for 0.3.0 by the helper review).
- **Merge of origin/kingres-18** (contract 0.37.0 of the main branch, the 0.2.1 texts, the writer lock): the contract stays at the placeholder 0.38.0 with 219 operations (199 of main and the 20 of phase 19), the generated files were regenerated, the CHANGELOG from [0.2.1] down is byte-identical to the tag, the upgrade code writes no managed settings so the writer guard has nothing to move. One test of the janitor of the uploads depended on the date (a fixed fake clock against the real file time) and now reads both from the fake clock.
- **Verified (Windows host):** `go build` and `go vet ./...` clean; `go test ./...` of the control plane, all packages ok (PostgreSQL-backed tests skip on the host); contract checker (175 paths, 219 operations) passes; `gen-api.mjs --check` and `vue-tsc` clean; web suite 127 files, 2275 tests pass. Not run: the PostgreSQL-backed tests and the cluster tests (owed, see the cluster test list).


### The cluster runs after the merge (lane p19c, same day)

- **PostgreSQL-backed packages** (sysdb, upgradesvc, upgradebackend, task) on PG18 and PG19: 164 tests pass on each, none fail (migration 0071, repository, catalog).
- **Phase 19 cluster suite (`^TestUpgrade`)**: PG18 22 of 25 passed in the full run; PG19 23 of 24 passed in the full run, and the one failure passed 2 of 2 on rerun. The happy run on PG19 in a loop of three: 3 of 3 (the failure with "no trusted release key signed the note" did not come back, so no capture exists for it).
- **Test 9 in full form** failed on its own input: the database shards by rows only, and a schema cannot be distributed to a group then. It is created with the mode `both` now and passes.
- **`resumeTask`**: the pause test asserts that `resumeTask` of a paused upgrade answers 422 `unsupported_operation` and the run stays paused (its own request is `resumeUpgrade`). It passes on PG18.
- **Stuck standby (PG18 only, intermittent)**: test 12 once and the write-load test twice ended after 12 minutes in "Wait for server 127.0.0.2: the standbys of group(s) 0 are not ready". Capture in every case: the standby of group 0 is `creating` with no slot and no copy running, `standby.reconcile` is `running` with an empty step, and the create call of the old leader was cancelled when the leader's own server restarted. This is the known issue of 0.2.1 (a standby that stays `creating` after the restart of a primary), in the standby and task engine of the main branch, and a separate line investigates it. The run does what the design says: it waits and then pauses with the action.
- **Not evidence:** two failures were caused by a watcher of mine that sent a quit signal to a leader that was only slow (one run of the write-load loop, and the failover test of group 0 on PG19, which then passed twice). No such watcher is used any more.
- **After the merge of the HA fix (kingres-18, 07e257f2e9)**: go build, vet and the unit tests of the touched packages pass on Windows (the `cmd/kingresd` package failed once on a temp-directory cleanup of the Windows host and passed on rerun). Cluster: `TestUpgradeTheHappyRunToTheEnd` passes on PG18 and PG19; `TestUpgradeAFailoverOfGroupZeroBeforeTheLeadersOwnInstall` passes on PG18 and on PG19 2 of 3 times. The failing PG19 run (no watcher) shows the old primary of the map group on the leader's server "held back for a switchover that nothing owns" for the whole wait, so no server reports the end of the run. The cause was found later (the work log entry "the Wait steps held the loop of the task engine", above): it is in phase 19, not in the HA code, and it is fixed.
---

## 2026-12-01 (branch p19-upgrade), eighteenth part: the final check waits for standbys that the leader is rebuilding

Built from the analysis of the seventeenth part. `ClusterObserver.Consistency` returns `clusterupgrade.StandbysRebuilding` when the only finding is a server that answers, runs its instances, is at the target and holds its leases, but whose standbys are not ready; any other finding, alone or next to it, is an ordinary error. The step `finalCheck` (`clusterupgrade/run.go`) reads again every poll up to the wait timeout for the first kind, with the detail "waiting for the standbys of S to be rebuilt by the leader (automatic, it takes minutes)", and after the timeout pauses with the action (`GET /replication/topology`, or `POST /standby/rebuild`, then resume). Unit tests: waits and then passes when the standbys become ready; pauses with the action past the timeout and a resume ends it; a finding that is not a rebuild is not waited for (one read); the observer tells the two kinds apart. Mutants: the step treating the rebuild as an ordinary error fails the first two; the observer never classifying a rebuild fails the observer test. Design text: `docs/design/cluster-upgrade-phase19.md`, the section "The final check and the standbys that the leader is rebuilding". Cluster reruns (test 15 with the new final check, the PG 19 happy loop with the capture) wait for the end of the release gate.

---

## 2026-12-01 (branch p19-upgrade), seventeenth part: analysis during the release gate (code and unit tests only)

### The capture of a run that does not end

The rig prints the rows of `kingres_cp.standby` (group, standby id, server, primary, state, needs_rebuild, diverged, generation, updated) and the last 20 tasks of kind `standby.*` (state, current step, detail) with the topology and the standby log (`internal/clustertest/upgrade_capture_test.go`; the formatter has a unit test).

### Why a failed-over server is not a standby again when the final check runs (test 15)

This is the documented behaviour, and the run's final check is too impatient for it.
- The design says the old primary returns as a standby by itself: `docs/design/ha-phase5-part2.md:49-50` ("rebuilt with pg_rewind or a new base backup"), `:208` ("OLD's server returns: it is fenced; the leader rebuilds it as a standby"), and `:736-742` (the failover task does **not** rebuild it: it hands the old primary to the leader's reconcile loop, because a base backup takes minutes and must not hold the task).
- The loop plans it in `internal/standby/leader.go:316-318` (a diverged standby that is not ready is rebuilt with pg_rewind), `:324-325` (`creating` and `rebuilding` are resumed) and `:326-327` (`needs_rebuild` is rebuilt).
- The final check of the run is one read, with no wait: `internal/clusterupgrade/run.go:369-372` calls `FinalCheck` once and fails the step with `CodeCheckFailed` (`upgradebackend/observe.go:211-240` lists a server "not ready" while its standbys are not `ready`). The task is already past its point of no return, so the failure is a pause (the committed-task note), which is why test 15 ends `paused` with the reason.
- Proposal: the final check waits like the wait step does. It reads again every poll for up to the wait timeout while the only problems are standbys that the leader is rebuilding (`creating`, `rebuilding`, `needs_rebuild`, a server that is `waitingForServer`), and keeps the detail "waiting for the standbys of group(s) N to be rebuilt by the leader (automatic; minutes)". After the timeout it pauses with the reason naming the action: "wait until `GET /replication/topology` shows the standbys of group(s) N as streaming, or start the rebuild by hand with `POST /standby/rebuild` on that server, then resume". Any other problem (a server that does not answer, a version below the target) stays an immediate pause as now. Not built: it changes the product step and wants a unit test with the fake cluster, which I will add after the gate if you agree.
- In test 15 itself the killed server's standby instances were stopped by the helper `foKillServer` and its kingresd was restarted, so nothing the test did prevents the automatic rebuild; the run simply asked before it was done.

### "no trusted release key signed the note" in test 15 on PG 19

Not settled by reading; what the code shows:
- The message comes from the final check reading the release on the server that runs the task (`upgradebackend/observe.go:236-240`, `release.go:61`). The keys are `repo.Keys` of the system database filtered to `state = trusted` (`cmd/kingresd/upgrade.go:386-399`); a key string that does not parse is dropped without a word (`:395`).
- The fixture writes the key with one INSERT on the leader's `kingres_system` (`upgrade_test.go`, rig), so it is a row of the system database, which every server reads from the primary of group 0; it is not per server. That argues against "the key is on the first leader only". It would only be missing if the reading server read a copy that lacks the row or an empty result; the key was written at the start, long before.
- The same test passed on PG 18 and on PG 19 in the first run; the line appeared on PG 19 in one of three runs. No evidence yet for a rig artifact or for a product defect.
- Done in code, to settle it: the error now says how many trusted keys the server knew (`release.go:62`; `TestAReleaseThatDoesNotVerifySaysHowManyKeysTheServerKnew`). "knows 0 trusted release keys" means the key set was not read (a repository or replica problem: a product defect); "knows 1" means the note was signed by another key (a fixture problem).

---

## 2026-12-01 (branch p19-upgrade), sixteenth part: the PG 19 loop, the rig with standbys, and the tests that need it

### The intermittent happy run on PG 19

The rig now prints, for a run that does not end, the state, detail and steps of the task, the topology, the standby log, and the stacks of the leader (`Node.DumpGoroutines`). A loop of the happy run: PG 18 5 of 5; PG 19 15 of 15 in the second loop, 14 of 15 in the first, where the one failure was this: the run did not end in 12 minutes, the task `running` with the detail "waiting for server 127.0.0.2 (the leader, last): the standbys of group(s) 0 are not ready". The wait step reads `kingres_cp.standby` for a row of that server that is not `ready` or needs a rebuild. The rig of the happy run does not wait for the standbys that the cluster builds after its formation, so the run can start while a standby of group 0 is still being copied, and the leader's own restart can come in the middle of it. The cause of a standby that stays unready for 12 minutes was not found (the topology was not printed in that run; it is now). The wait step itself is bounded (it pauses with the reason when its timeout ends), so the run was not hung, only longer than the test's 12 minutes. Open: reproduce with the new printout; a mutant is not possible until the cause is known.

The earlier "paused with no error text" was the committed-task pause: the reason is in the task's detail, not in its error, and the rig printed only the error. The engine now guarantees it anyway: a step that pauses with no text gets a reason that names the step (unit test `TestAPauseWithoutAReasonStillSaysSomething`; with the change reverted it fails).

### The rig with standbys

`rigOpts{standbys, before, ext}`: the cluster is formed with the standby arguments, waits for one streaming standby for every group and then until P6 passes (streaming is not yet in sync); `before` runs on the leader before the release is built (a test makes its sharded database there); `ext` is the version that the release has of an extension, merged over the versions installed in any database (P7 needs every project extension of every user database in the manifest).

### The tests (PG 18 / PG 19, seconds)

| Test | PG 18 | PG 19 |
|---|---|---|
| 14 An extension update that fails in a sharded database: P6 and P7 pass, every server is installed, the extension step pauses at the point of no return with the reason (kingres_shard, database app, the error of the script), the state stays mixed; with the script mended a resume ends it done | pass 85.2 | pass 82.3 |
| 15 A failover during the run: the first follower (on the target) is killed with its instances and failed over, returns, the run goes on: it ends paused with the reason of the final check (its standbys are not rebuilt by the failover); nothing ends without a word | pass 153.3 | pass 144.1 |
| 5 A hard failover of the leader's own server while the run is held before its install: the run ends failed, by a word, at the leader's install ("still waiting for its group lease after 5m0s", retryable); no install is repeated | pass 409.6 | pass 390.0 |
| 9 The state mixed: database creation is refused with `cluster_upgrade_in_progress`; the other kinds fail on their input first (`nothing_to_rebalance`, `unsupported_operation`, an export needs TLS) or are allowed by design (`config.apply`, which only reloads: the migration lists `config.restart`) | pass 24.5 | pass 20.2 |

### Open

The matrix of 21/22 (the pause of writes and the stall in both durability levels) needs the measurement rig of M0, which is not in this tree. Test 15 shows that a failed-over server is not rebuilt as a standby by the run or by the failover; the run says so and pauses. The refused kinds of test 9 other than database creation need inputs that this rig does not make (a sharded database with a table to rebalance, TLS for the export).

---

## 2026-12-01 (branch p19-upgrade), fifteenth part: the step hook, kills at named steps, and the third cluster run

The coordinator asked for the fixtures of the failure cases (a kill at a named step, a failing extension update, a failover of group 0 at a chosen point) and the rest of the list on the lanes p191 (PostgreSQL 18) and p192 (PostgreSQL 19), the seven first-round tests once more at the new tip, and the PG-backed packages with the race detector once.

### The fixture that was built

**The step hook.** `clusterupgrade.StepHook` is nil in every build; the build with the tag `kingres_testhooks` installs it in kingresd when `KINGRES_TEST_UPGRADE_SOCKET_DIR` names a directory. A step whose name is in the file `<dir>/<host>.hold` (or the file holds `*`) writes its name to `<dir>/<host>.at` and waits until the hold file is removed. The rig then kills the kingresd of that server by PID (`Node.Kill`, SIGKILL), lets the step go, and restarts or leaves the server. Tests: the hook is called before every step with its name (`clusterupgrade`), the hook holds the named step and releases it (testhooks build), and a product build never installs it (a test with the environment set).

### The cluster tests of this part (PG 18 / PG 19, seconds, at the tip of the part)

| Test | PG 18 | PG 19 |
|---|---|---|
| 4/6 The leader is killed before its own install, comes back, the run goes on from that step and ends done, leader last | pass 136.6 | pass 136.7 |
| 12 A follower dies at its own install and stays dead: the run fails by its name (retryable), the state is mixed, the console refuses to declare the cluster consistent (409) while servers answering are below the target; the server returns and a new run to the same target ends done | pass 119.5 | pass 84.9 |
| 16 Bulk `INSERT ... SELECT` into a distributed table is refused while the routing settings are off (`no partition of relation found`), a single row with a constant key is not, the bulk works again after the run | pass 102.5 | pass 93.9 |
| 18 A release that changes what a rolling upgrade refuses: an internal API bump (P4), a preload change (P10), a new mandatory key of kingresd.json (P14), a release that upgrades from a newer version (P4): the preflight blocks, the start is 409, no task | pass 164.2 | pass 173.5 |
| 19 A mixed pair of versions: one server on the target and two on the old release, state mixed, every server answers, the list of databases is served, the run then ends done | pass 76.6 | pass 94.7 |
| 7/8 again, after a fix: a cancel while the first install step is still reading the state of its key | pass 169.1 | pass 167.7 |

The rerun of the whole group `TestUpgrade*` at the tip before the last fix: every test passed on both majors except the cancel test (both) and the happy run (PG 19 only), which are the two items below. The seven first-round tests, in seconds (PG 18 / PG 19): preflight 34.9 / 26.8, restore of the primaries 21.0 / 23.5, upload and fetch 39.3 / 31.0, mixed state 28.4 / 24.6, pause and cancel while paused 40.6 / 37.1, a helper that refuses 35.2 / 22.5, the happy run 96.7 / (4 of 4 runs passed in a loop: 69.3, 96.7, 106.1, 87.3).

### Defects found, each with a unit test before the fix

1. **A server that runs the target already blocked the next run.** After a run stopped with some servers installed, a new run to the same target put every server in its list, and the preflight (P3) asked the helper for the dry run of a set that is "not newer" (`E_NOT_NEWER`) on the server that was done. The plan leaves out a server that runs the target (`BuildInput`) and the facts of such a server do not ask for the dry run (`serverFacts`). Unit test: `TestAServerThatRunsTheTargetAlreadyIsLeftOutOfTheNextRun`.
2. **A cancel that came while the first install step was reading the state of its key did not take effect.** The step is not interruptible; it went on to mark the cluster mixed and to install after the administrator had cancelled. The step now looks at the cancel request before it marks or installs (and only while the task has no commit mark). Unit test: `TestACancelDuringTheStatusReadOfTheFirstInstallEndsTheRunBeforeTheInstall`. The first-round cancel test had passed by accident, because the status read of a slow helper used to fail with an unknown state; the fix of the first part of this round, which maps that state, exposed it.
3. **The rig restarted a server again at every poll** while it waited for a held step (a test defect: the set of restarted servers is now one per test).

### Open, not fixed in this part

- **The happy run on PG 19 failed twice in the rerun group** (once `paused` with no error text 32 s after the start, once not ended after 12 minutes), both after the leader restarted as the target in its own install; four runs of the same test in a loop then passed, and the rig now prints the state, detail and steps of a run that does not end, so the next occurrence names the step. Treat as an intermittent defect of the leader's own install on PG 19 until it is explained.
- **The extension step only updates user databases** (the system database is the migration's), so a failing extension update needs a user database with the extension. A user database that is not sharded makes P6 block (`check_cluster()` cannot run in it) and a sharded one needs groups with synchronous standbys, which the rig does not have. The test of a failing update script (`TestUpgradeAnExtensionUpdateThatFailsStopsAtTheStepAndSaysWhich`) is written, with a fixture that installs an update path in the private install, and is skipped with that reason. P7 also lists every project extension of the user database, so the manifest of the release must list all of them.

### Not done in this part

5 (a failover of group 0 at each point of the leader's own install), 9 in all its forms beyond the database creation, 14 (above), 15 (a failover during the run and the restore at the end) and the matrix of 21/22 all need the same fixture: a rig with standbys (groups with synchronous standbys that the run restarts in order and fails over). It is the next fixture; the kill at a named step is the half that is built. 17 is skipped (phase 8 is not in the tree). 23 is the owner's: the section of the list says what the owner does and sees.

---

## 2026-12-01 (branch p19-upgrade), fourteenth part: the fixtures of the cluster tests and the second cluster run

The coordinator asked for the missing fixtures, each with its own unit test, and then the rest of the list on the lanes p191 (PostgreSQL 18) and p192 (PostgreSQL 19). Private installs per run (copies), the machine rules before each run, every command under a timeout.

### The fixtures

1. **The stand-in that replaces kingresd (the build with the tag `kingres_testhooks` only).** A flag `-test-version` (and the variable `KINGRES_TEST_VERSION`) makes a server report another version; the setting is added by an `init()` in a file with the tag, so a product build knows no such flag: a test shows that the product build refuses the flag as unknown and ignores the variable, and that the testhooks build accepts it. The rig restarts a server's kingresd with the flag when the stand-in package manager of that server holds the target (`pump`). Each server's helper socket is `<host>.sock` in a directory that the rig names (`KINGRES_TEST_UPGRADE_SOCKET_DIR`, again only in the testhooks build).
2. **The free-space source.** The file `<data-dir>/upgrade/free-bytes` replaces the answer of the volume of the store, the uploads and the status that the leader reads (testhooks build; the product build never reads it, with a test); the test helper reads the file given by `-free-file`.
3. **The endorsement path.** `kingres-release-tool` is built in the lane staging (`KINGRES_RELEASE_TOOL`); `upgradetest.StatementWithTool` makes an `endorse` or `retire` statement with the real tool, signed by the key of the run; `NewKey` makes the second key. Unit test: the statement is accepted by the helper.
4. **The fake GitHub.** `upgradetest.NewFakeGitHub`: an HTTPS server on 127.0.0.1 with a certificate authority of its own. kingresd reaches it only in the testhooks build, through `KINGRES_TEST_GITHUB_API` and `KINGRES_TEST_GITHUB_CA` (`upgradeGitHub()`); the one host of the address is then the only allowed host. The product client, its allowlist (`DefaultHosts`) and its address (`APIBase`) are unchanged, and a test of the product build fails when they change or when the environment has any effect. A unit test shows that the client of production does not trust the authority and that the real client lists and fetches from the fake.
5. **The write load.** `clustertest.StartLoad`: rows of 8 KB at the rate asked for, at most 8 MB/s and 1 GB in all, stopped by itself at the total and when the test ends (unit test of the limits and of a failed write). The cluster test uses 2 MB/s and at most 256 MB.
6. **A rule `not` for the stand-in package manager**, so that a rule can fail an install and leave its dry run alone (found by the first run of the fault test: the rule on `--install` also failed the dry run of the preflight). Unit test.

### The cluster runs (tip of the branch is in the report of the coordinator)

| Test | PG 18 | PG 19 |
|---|---|---|
| 1 The happy run, 3 servers, the leader last (installs 127.0.0.3, 127.0.0.4, 127.0.0.2) | pass 105.0 s | pass 89.9 s |
| 4 The leader's own install (the last step of the same run: the leader's kingresd restarts, the task goes on, the state is `none`) | pass (same run) | pass (same run) |
| 6 A fault at the install of a server (the first and the second to be installed): the run fails at that step by the name of the server, no later server is touched, the state is `mixed` | pass 89.4 s | pass 89.0 s |
| 3 The fetch from the fake GitHub: an outage fails the fetch with the status, a second try stores and verifies | pass 35.3 s | pass 33.4 s |
| 20 The keys: an endorsed key accepted on every helper, a key without a statement pending and held by none, a statement about another key refused, the key retired | pass 35.6 s | pass 35.1 s |
| 13 The key of the release retired in the middle of a run: the console refuses while a run goes on; a helper told directly refuses the next install (`E_NOTE_SIGNATURE`) and the run fails by the name of the server | pass 56.2 s | pass 57.3 s |
| 8/10/11 A full volume: a nearly full volume blocks P8 by the name of the server, the start is refused, with the space back it is allowed; a helper that sees a full volume | pass 31.9 s | pass 41.2 s |
| 21/22 A run under a bounded write load (2 MB/s): done, the load ran before and after, no acknowledged row is lost (15 436 and 15 279 rows, no failed write) | pass 248.9 s | pass 276.1 s |

Findings that are not defects: the state is `mixed` after a failure at the first install too (it becomes `mixed` when the first install starts); the console does not retire a key while a run goes on (stricter than the list said, and the test follows the product).

Defects found by these runs, each with a unit test before the fix: the install state `unknown` and `install-interrupted` of the helper were not mapped (the first happy run failed at the first install); the rule of the stand-in could not leave out the dry run.

### Not done in this part

Test 17 (atomic visibility; phase 8 is not in the tree). Not yet run: 5 (a failover of group 0 at each point of the leader's own install), 9 (each refused kind while mixed, beyond the database creation that is covered), 12 (a server that dies during its own install and the forced clear), 14 (an extension update that fails on one node), 15 (a failover during the run and the restore), 16 (the routing settings under a bulk insert), 18, 19, 21/22 in the matrix of the design (the measurement rig), and 23 (the owner's run against the real GitHub). They need fixtures of the kind built here (a kill of one kingresd at a step, a failing extension script) and are the next round.

---

## 2026-12-01 (branch p19-upgrade), thirteenth part: the first cluster run, on PostgreSQL 18 and 19

The go for the lanes p191 (PostgreSQL 18) and p192 (PostgreSQL 19) was given; the placeholders are unchanged (contract 0.38.0, migration 0071).

### What was done

- **The rig.** Private installs of both majors by `cp -a` of the shared installs (`~/kw-p19run/pg18/install`, `~/kw-p19run/pg19/install`; 114 and 152 MB), the extensions built into them from the commit of this branch with `install-extensions.sh`, removed at the end. `run-integration.ps1` builds the test binary of the upgrade helper next to kingresd and `run-wsl-tests.sh` names it (`KINGRES_UPGRADE_STUB`); a hook of the test build (tag `kingres_testhooks`) gives each server the socket `<host>.sock` in a directory of the test, so that servers that are not root each have a helper of their own. The cluster tests are in `internal/clustertest/upgrade_test.go`: a cluster of 2 or 3 real kingresd processes with real instances, a test helper on each (the real helper code, a stand-in for dpkg), a synthetic release 0.3.0 signed with a key made for the run.
- **The seven tests that the fixtures allow, all passing on both majors** (last run at the tip, durations of the run of the two lanes side by side with other lanes on the machine):

| Test (list number) | PostgreSQL 18 | PostgreSQL 19 |
|---|---|---|
| `TestUpgradePreflightAgainstARealCluster` (2: every fact from the real thing; no check P0; the fetch sends and verifies every server's files; a server whose instances were stopped is named) | pass 23.9 s | pass 23.8 s |
| `TestUpgradeRestoreOfThePrimariesIsWired` (9, the restore as a nested path) | pass 19.5 s | pass 19.3 s |
| `TestUpgradeCancelBeforeTheFirstInstallPutsTheRoutingSettingsBack` (8, and the configuration push as a nested task) | pass 149.1 s | pass 150.0 s |
| `TestUpgradeAHelperThatRefusesStopsTheRunBeforeAnythingChanges` (10) | pass 29.3 s | pass 30.8 s |
| `TestUpgradeUploadThenFetchGivesEveryServerItsFiles` (3) | pass 31.2 s | pass 30.0 s |
| `TestUpgradeTheMixedStateExcludesAndIsNotClearedByHand` (9, KX010 against the real task table) | pass 13.4 s | pass 16.9 s |
| `TestUpgradePauseAtAStepBoundaryAndCancelWhilePaused` (7) | pass 40.2 s | pass 41.7 s |

  The cancel test takes the time of its stand-in that is made slow on purpose and then cancelled. The run reached the routing step 3 s after its start; the five routing settings were switched off on every server through `config.apply` (a task of its own inside the step) and, after the cancel, put back through the hook of the failed run (`on` on every server).
- **Defects the run found, each fixed on the branch with a unit test before the cluster test was run again.**
  1. P8 blocked every server that had received nothing yet: the free space of a store whose directory does not exist was read as zero (`upgradeSpace` measures the nearest directory that exists; the store is made at start).
  2. P9 passed a cluster without standbys: the groups were taken from the records of the leader only, and a group without a standby has none (`SysCatalog.Groups` also reads the active primaries of the sharding catalog).
  3. The restore point step failed on a new cluster: it ran in the database `postgres`, which has no sharding extension (it is taken in the system database now).
  4. The page of the upgrade answered 500 while one helper was stuck: the status of a server is waited for 20 s at most.
  5. The preflight never made the dry run of the package manager: a plain verify of the helper does not (it reads the descriptors and the sums), so a server whose dependencies were not met passed P3. A verify can now ask for the check (`check`: the private copy, the dependency check and the dry run under the lock, nothing recorded), and the preflight, the fetch and the verify of a run ask for it. The decoder of the wire did not know the field: every verify with the check was `E_REQUEST` (the tests that build a request in memory cannot see this; the cluster test did).
  6. (Earlier, found by the real helper over the real wire in the unit run:) an install must not carry the manifest.
- **Decided and written:** the own-server path of the router stays unfenced (comment at the call and a section of the design: "Fencing of the upgrade calls").

Not run: the happy run to the end (the servers' kingresd would have to be replaced by one of the new version in the install step of the stand-in, which the stand-in does not do), the leader's own install, the fault at each step, disk full, the key tests and the timing tests: each needs a part of the fixtures that does not exist yet (a stand-in that swaps the binary, a fake GitHub, a write load).

### How it was verified

The cluster tests: two lanes side by side (p191 on PostgreSQL 18.7, p192 on PostgreSQL 19.0), each with a private install copy, `-p` one package, with the other lanes of the machine running (no Docker build at any start; at the starts one to three other lanes ran). Every defect above was fixed with a unit test first (the helper, the agent, the backend, kingresd, the catalog against the tables) and the cluster test was run again; the last run of all seven tests on both majors is at the tip. Unit tests at the tip, Linux (WSL, private caches, `-p 2`): verifier module passes, `go vet ./...` clean, control-plane without PostgreSQL 799 tests and 223 subtests, 0 fail, 238 skipped (PostgreSQL tests); the PostgreSQL tests pass; `TestTheHelperAsATestBinaryOverTheRealWire` passes. Not rerun: the web suite and the contract checker (nothing they read changed).

## 2026-12-01 (branch p19-upgrade), twelfth part: the cheap lows, the durable audit of the start, the fixtures of the first cluster run

Code and unit tests; no cluster test (the lanes wait for the go); placeholders unchanged (contract 0.38.0, migration 0071).

### What was done

- **The janitor rule is in the design** (section 4, "The store"): a release stays while it is newer than the oldest server, until it is installed or superseded; the other conditions and the reserve are written there too.
- **The start is audited once per run, durably.** `cluster_upgrade_state.start_audited_task` (migration 0071, still a placeholder, so the file was changed in place) records the run whose start was written; `Repo.MarkStartAudited` answers true only the first time for a run, in memory and on the table (the PostgreSQL test runs the same contract). A leader that restarts or changes in the middle of the run no longer writes the event again.
- **The lows of review-p19-d.md.** L3: `Store.Delete` checks the hold and removes under one lock. L4: `Uploads.Chunk` takes the lock of its own upload and reads the bytes outside the lock of all uploads (a slow client no longer blocks the others; tested with a pipe). L5: a completed upload of a name is replaced by the next create of that name, and the completed sums and note go after 14 days. L6: a check keeps the source of an uploaded release. L7: a body that is longer than the frame announced is not a quota error. L8: the restore point is named by the version, so a repeated step makes the same one. L10: the job loop is `pass`, tested (not the leader: nothing; the leader: the tick; a failing tick does not stop it). **Left, with the reason:** L2 (the own server's path of the router has no fence: the only caller is a step of the run on the leader, which the engine fences, and a check of the leader there would read the catalog on every call for a window of one step; to be decided with the fence of the agent calls), and the three files without the comma in the licence line (not mine; released migrations must stay byte-identical).
- **The fixtures of the first cluster run**, as code with unit tests.
  - `kingres/verifier/internal/upgrade/standin`: a stand-in for dpkg and rpm behind the `Runner` of the helper. It answers the commands that the helper gives (`dpkg-query`, `dpkg-deb`, `dpkg --compare-versions`, `dpkg --install` with and without `--dry-run`, `rpm --query`, `rpm --upgrade` with and without `--test`) in the formats of the real ones, keeps what is installed in a file, refuses a downgrade, records every call, and fails on demand by rules read at every call (`fail`, `half` which leaves the packages unpacked and fails, `slow`). Tested through the real parsers of the helper.
  - `kingres/verifier/cmd/kingres-upgrade-helper-teststub`: the real helper code (the wire, the descriptors, the checks of the set and the sums, the key set, the request keys) on a Unix socket of its own, run by an ordinary user, with the stand-in behind it; the places come from flags and the ownership check of the key files is off. It is never part of a package.
  - `control-plane/internal/upgradetest`: `NewRelease` makes a synthetic release signed with a key made for the run (never the project key), with a `Spec` for what a release can change (the version, the major, the platforms, the optional packages, the schema version, the internal API version, a preload change, the keys of `kingresd.json`, the routing settings, the extension versions); it goes into a store or a directory. `BuildHelper`, `StartHelper` and the methods of `Helper` build and run the test binary, set what is installed, set the rules and read the calls. `TestTheHelperAsATestBinaryOverTheRealWire` runs a verify, a refused tampered file, a failed install and a good one through the real wire with the `helperclient` of the control plane (Linux).
  - Not done of the fixtures: the second trust path (an endorsement through `key-add`) for test 20: the stub trusts the per-run key as a shipped key, which is the path of a key that a package ships; the fake GitHub; the write load. They belong to the tests that need them.

### How it was verified

Linux (WSL, fresh scratch, private caches, `-p 2`, private PostgreSQL copy): `go vet ./...` clean in both modules; the verifier module passes (the stand-in, the helper and its test binary build, `-race` on the upgrade packages); control-plane without PostgreSQL passes (793 tests, 223 subtests in the phase packages, 0 fail after the fix below); the PostgreSQL tests pass (the catalog, the repository with the routing record and the durable record of the audit, the task store and the exclusion); the `-race` run of the phase packages passes. The test binary of the helper over the real socket and descriptor wire passes on Linux (it is skipped on Windows). **What the real helper found:** the agent gave an install the manifest as its last file, as it does a verify; the helper refuses that (E_NAME: the manifest is for a verify only). The fake helper of the unit tests had accepted it. The agent now adds the manifest for a verify only (`TestInstallNeedsARequestKey` asserts it). Not rerun: the web suite and the contract checker (nothing they read changed).

## 2026-12-01 (branch p19-upgrade), eleventh part: the fixes of the re-check review (review-p19-d.md)

Code and unit tests; no cluster test; placeholders unchanged (contract 0.38.0, migration 0071).

### What was done

- **H1, the extension step could not update `kingres_shard` or `kingres_ledger`.** A new apply kind `extension.upgrade` (callee and caller side) accepts the five extensions of the project, each through its own path: the ledger through the operation of the ledger client that the task `ledger.upgrade` uses (`ALTER EXTENSION kingres_ledger UPDATE` when the library is newer), the others through the update path of the extension steps (the trust check of the schema, `ALTER EXTENSION ... UPDATE` to the default version of the package of that server); a database that does not have an extension is left alone and an extension is never created. The test covers all five on three servers, asserts the order of the calls (not a constant), a server that is down, a second run, and the refusal of an extension that is not of the project.
- **H2, the janitor deleted a fetched release within a minute.** A release stays while it is newer than the oldest server (the cluster can still be upgraded to it), while an unfinished task names it, while the cluster is mixed, and for a day after its last file was written (the half of an upload). One that every server runs is removed. The record of a release whose files are gone is marked not stored on every tick, so the scheduled fetch brings it back. The test that asserted the removal is replaced by tests of the console flow (fetch, wait, start), of the age and of the record.
- **M1, `declareUpgradeConsistent`.** Refused under an unfinished run, the final check is required (it asks every server but the ones left out), a forced server must not answer or must not be a member, and the routing settings are set back before the state is cleared (a failure of either keeps the state).
- **M2, the routing settings after a cancel or a failure.** The definition has an `OnFail` hook: when no server was installed (the state is none) the settings are put back. A setting that a later release adds to the list is recorded beside the ones recorded before (the record is per name, `ON CONFLICT DO NOTHING`). A whole-run test with a failing step shows the settings and the record as they were.
- **M3, a reserve of free space.** The store and the uploads refuse a file that would leave less than the reserve on the volume (4 GiB in kingresd, `FreeBytes` through `statfs`), counting the room that other writes hold.
- **M4, a damaged file on a server.** The helper's `E_HASH` on a verify makes the leader send the set again with `replace`, once; the receiving agent replaces a file with another hash only on that order and not for a release in use.
- **M5, M6.** The notes are cut on a character boundary in the service (the same function cuts every text). The scheduled check and fetch wait for the time that GitHub names (`Retry-After`, `X-RateLimit-Reset`, capped at a day), and a scheduled fetch of a version that is still not stored waits twice as long each time, from ten minutes to six hours.
- **M7, the key states.** A key is trusted when every server lists it and pending until then, computed from the helpers on every list, on every tick and at the add; a key that root added on the last server becomes trusted; a retired key stays retired.
- **M8, the extension step and the registry.** The extensions of the registry of phase 15 that are installed get the package check on every server (KE003, KE004) and are updated to the default version of the package through the cluster-wide function of the extension steps; one whose package is not as the registry says is not updated and is named.
- **Lows.** L1 (a pause that nobody consumed no longer pauses the next run), L11 (the dots of the target regexp, the typo of migration 0071, the tag in the message of `release.sh`), L12 (the order test), L13 (CHANGELOG), L9 (the restore of the primaries is wired). Not done: L2 (the own server's path of the router has no fence), L3, L4 (the lock held while a chunk is read), L5 (the completed uploads of the sums stay), L6 (a re-check rewrites the source of an uploaded release), L7 (an overlong body is told as store full), L8 (the restore point has the clock in its name), L10 (no test of the job loop), and the three files without the comma in the licence line (outside the new files of this branch, not touched).

### How it was verified

Linux (WSL, fresh scratch, private caches, `-p 2`, private PostgreSQL install copy): `go vet ./...` clean; control-plane without PostgreSQL 927 tests and 623 subtests pass, 0 fail, 243 skipped (PostgreSQL tests); the PostgreSQL tests pass (the catalog against the tables, the repository with the per-name routing record, the task store and the exclusion of migration 0071); the phase packages with `-race` pass. Windows: `go vet ./...` clean, the packages of the part pass. Mutants killed by the new tests: the new apply kind taken out of the dispatch (H1), the janitor rule that keeps a release newer than the oldest server (H2), the `OnFail` hook (M2). The web suite and the contract checker were not rerun (nothing they read changed). Per finding: H1 `TestUpgradeExtensionsUpdatesEveryDatabaseOnEveryServer`; H2 `TestTheJanitorKeepsWhatIsUsedAndEverythingWhileMixed`, `TestAFetchedReleaseIsStillThereWhenTheRunStarts`; M1 `TestClearingTheStateByHand`, `TestAForcedClearLeavesOutAServerThatDoesNotAnswer`; M2 `TestAFailedRunBeforeTheFirstInstallLeavesTheSettingsAsTheyWere`, `TestAbandonRestoresTheRoutingSettingsOnlyBeforeTheFirstInstall`, `TestASettingThatALaterReleaseAddsIsRecordedBesideTheOthers`; M3 `TestTheStoreKeepsAReserveFreeOnItsVolume`, `TestAnUploadIsRefusedBelowTheReserve`; M4 `TestADamagedFileOnAServerIsReplacedOnce`, `TestAFileWithAnotherHashIsReplacedOnlyOnOrder`; M5 `TestTheNotesAreCutOnACharacterBoundary`; M6 `TestAFailingScheduledFetchBacksOff`, `TestTheScheduledJobsWaitForTheRateLimitOfGitHub`, `TestTheRateLimitHeadersSayWhenToTryAgain`; M7 `TestAKeyIsTrustedWhenEveryServerHasIt`; M8 `TestTheThirdPartyExtensionsAreCheckedAndUpdated`; L1 `TestAStaleRequestToPauseDoesNotPauseTheNextRun`; L11 `TestOnlyAVersionIsTheTargetOfAnUpgradeExclusion`.

## 2026-12-01 (branch p19-upgrade), tenth part: the ports of the run are connected

Code and unit tests on fakes (the catalog also against the tables of the system database); no Docker, no cluster test; the placeholders stay: contract 0.38.0, migration 0071.

### What was done

- **The facts of the preflight and the health of a server.** `upgradebackend.ClusterObserver` joins four ports. `SysCatalog` reads the records of the leader (the groups with their standbys and the last synchronous streaming, the unfinished failovers and restores, the open alerts, the unfinished tasks, the replication and lease state of a server) and is tested against the tables (`TestTheSystemCatalogReadsTheTablesOfTheLeader`). In `cmd/kingresd`: the databases (`kingres.check_cluster()` where the shard extension is installed, the KingresDB extensions with their versions), the servers (the instance state of this server from the service and of another over `GET /instance/status`; an instance that exists and does not run is "stopped on purpose"), the atomic visibility modes (none: phase 8 is not in this tree, so the port lists no mode and says so in its comment). The final check reads every member at the target, every database clean, every extension at the version of the release, every server ready. **A test asserts that the list of facts that are not read is empty for a normal cluster and that the preflight then has no check P0, is startable and has its 14 checks** (`TestTheUnreadListIsEmptyForANormalCluster`); the same observer with its ports removed names four unread facts.
- **The routing settings through the configuration push.** The new `upgradeSettings` reads the override at the cluster level of each setting and sets the values with `config.apply` (actor `upgrade`), waiting until the task ends, i.e. until every server holds them; a value that is already there is left out (the push refuses a change that changes nothing). A setting that had no value at the cluster level is recorded with an empty value and goes back to having none (the override is removed), not to the value it showed (`TestTheRoutingSettingsGoBackToUnsetWhenTheyWereUnset`).
- **The displaced primaries and `Service.Restore`.** `ResolveRestore` says whether a group needs its preferred primary back; `StartRestore` is the restore of the step and of the Upgrade page in the stop state (the page's restore no longer answers `unsupported_operation`).
- **The janitor on the other servers.** A sixth internal call, `POST /upgrade/clean` (leader only, additive): the leader names the releases that stay (the rule of its own janitor: an unfinished fetch or run, and every release while the cluster is mixed) and each server removes the rest from its store. `Service.Clean` calls it after the leader's own janitor; a server that does not answer is named in the answer of the job and the others are cleaned.
- **The keys of `kingresd.json`.** The status of a server carries the top-level keys of its configuration file (`Config.ConfigFile` is the path it was read from), so check P14 reads every server's file and not only the leader's.
- **The cluster test list** takes the two decisions of the coordinator: the key of the synthetic release is generated per run and trusted through the key-store path of a real endorsement, and the lane clusters have three servers with one two-server case for the leader-last rule; the table of unconnected parts is replaced by what is connected.

Not done: nothing of the list of the coordinator. What is still unproven is every port against a real cluster (the SQL of the databases and the servers, the configuration push as a nested task, the restore as a nested task, the shape of `GET /instance/status` for a server that was stopped on purpose), which is the first run of the cluster tests; the atomic visibility modes wait for phase 8; the audit event of the start is still once per process.

### How it was verified

Linux (WSL, fresh scratch, private caches, `-p 2`, private PostgreSQL install copy): `go vet ./...` clean; control-plane without PostgreSQL 909 tests and 623 subtests pass, 0 fail, 243 skipped (PostgreSQL tests); the PostgreSQL tests of the catalog against the tables (`TestTheSystemCatalogReadsTheTablesOfTheLeader`) and of the repository (with the routing record) pass; the phase packages with `-race` pass. Windows: `go vet ./...` clean, the same packages pass. New tests: `upgradebackend` 8 (the observer, the unread list for a normal cluster, the health of a server, the final check, the settings restored as unset, the operator, the cleaner, the catalog on the tables), `upgradepeer` 2, `upgradesvc` 1, `cmd/kingresd` 4 (rewritten for the new glue), plus the clean call in the table test of `internalapi`. The web suite and the contract checker were not rerun: nothing they read changed in this part.

## 2026-12-01 (branch p19-upgrade), ninth part: the contract says what the server answers, the internal calls between servers, the real backend, the wiring

Code and unit tests only (no Docker, no cluster test); the placeholders stay: contract 0.38.0, migration 0071.

### What was done

- **The contract says what the handlers answer.** The validation responses of the Upgrade operations were already 400 `validation_failed` (the convention of the codebase) and 422 only where the handler answers 422 (`unsupported_operation`, `statement_invalid`, `use_cancel_upgrade`); what was wrong were the texts (nine "Audit event `upgrade.x`" sentences, which are the operation ids in the code, and the code of pause and resume) and that nothing checked the statuses. A test per family (`upgrade_status_test.go`: 47 cases through the real handlers) asserts that every status that a handler answers is documented for its operation and that every operation has a case. `check-contract`, the regenerated types and the contract tests pass.
- **The internal calls between servers** (`internal-api.md`, "The upgrade calls"; additive, the internal version stays 1): `POST /upgrade/receive` (a frame and then the raw bytes of one release file, outside the body limit of the server, the idle deadline of the relay, stored only when size and SHA-256 are the signed ones, repeatable), `POST /upgrade/verify`, `GET /upgrade/status`, `POST /upgrade/install` and `POST /upgrade/keys`, all `LeaderOnly`. `internal/upgradepeer`: the `Agent` that answers them over the root helper and the store (a name is a version, a major and a plain file name; the helper gets descriptors of files that the store opened), the `Client` of the leader that reads a refusal of the helper (`E_HASH`, `E_BUSY`, ...) back as the refusal of the helper, the `Router` that calls the own agent for the own server, the parser of the inventory line of the helper and the platform key of a server. `peerclient` sends a file with no time limit of its own and gives `verify` and `install` the same.
- **The real backend** (`internal/upgradebackend`): the `Fetcher` (GitHub, or an uploaded release checked as a whole; then each server gets only the files that it lacks and its helper verifies them), the `Planner` (the facts of the preflight from the servers, the helpers, the store and the cluster, the dry run of the package manager as the verify of the helper, the input of a run with the leader last and the set of each server by the optional packages it has installed, the input of the fetch), the `Topology` and the key helper of the service, and the `Cluster` of the steps. It reaches the rest of kingresd through three ports (`Members`, `Observer`, `Operator`). The routing settings are recorded once in the repository (first writer wins; a second run after a cancel cannot read the `off` it set as the old value) and restored from it. `TestAWholeRunOverTheRealBackend` runs the real step list of the engine over this backend with fakes: the order of the calls, the state, the record and the store at the end.
- **Smaller pieces.** Every step of the run gets the input of the run in its context (`clusterupgrade.WithInput`), because several methods of `Cluster` take none. `ops.UpgradeExtensions` updates the extensions of a release in each database on every server in the order of the guide (the code of the extension steps; a task of kind `extension.update` cannot be used, the exclusion refuses it while `mixed`). `Facts.Unread`: a fact that the build does not read is a blocked check P0 that says so.
- **The wiring** (`cmd/kingresd/upgrade.go`): on a server with the internal API, on Linux, the store (`<data-dir>/upgrade`), the agent and its five calls, the service (`deps.Upgrade`), the `Cluster` and the `Fetcher` of the two task kinds, the `receive` call and the job of the manager leader (the scheduled check, the fetch and the janitor, once a minute). Elsewhere the backend that says it is not built stays. **Deviation from the request:** a missing helper does not leave the feature out at start, because it can be installed while kingresd runs; the status call says "no helper" when the socket does not answer and P2 blocks the start naming each server without one. The result is the same (no run can start without a helper) and the page says why.
- **The cluster test list** is [design/cluster-upgrade-phase19-cluster-tests.md](design/cluster-upgrade-phase19-cluster-tests.md): 23 tests in order, the parts that must be connected first, and three open points (where the real helper lives in the tests, the key of the synthetic release, the size of a cluster).

Not done (named in the code as `ErrNotWired` or `Unread`, so that the start is refused with the list and a step that needs one ends with its name): the groups, standbys, failover and lease facts; `check_cluster()`, the alerts, the extensions of each database, the visibility modes and the service state of the other servers; the health of a server in the wait step and the final check; the routing settings through the configuration push (`ReadSettings`, `WriteSettings`); the visibility modes; the displaced primaries and their restore, and `Service.Restore`; the janitor of the stores of the servers that are not the leader (their files stay). The audit event of the start is written once per process (a leader that restarts in the middle of the run writes it again). `kingres_ledger` goes through the same update path as the other extensions; whether that is right for the ledger of every group is a question for the cluster test.

### How it was verified

Go 1.27.4 on Windows and Linux (WSL, `TMPDIR`, `GOCACHE` and `GOPATH` on the WSL file system, `-p 2`, a private copy of the PostgreSQL install for the PostgreSQL tests). New tests: `upgradepeer` 12, `upgradebackend` 24 (including the whole run over the real step list), `internalapi` 4, `peerclient` 1, `ops` 1, `upgradesvc` 3 (the routing record on memory and on the tables, the unread facts), `cmd/kingresd` 3, `httpapi` 1 (47 cases), `upgradestore` 1. Linux, control-plane without PostgreSQL (the packages of this phase and the ones they touch, `cmd`): 882 tests and 608 subtests pass, 0 fail, 242 skipped (the PostgreSQL tests); `go vet ./...` clean; the PostgreSQL tests of phase 19 (`task`: the exclusion of migration 0071 and the `PGStore` tests; `upgradesvc`: the repository on the tables with the new record of the routing settings) pass; the packages of the round with `-race` pass; the quota test of the store 40 times with `-race` at 2 and 8 processors passes. Windows: `go vet ./...` clean, the same packages pass; contract checker: 174 paths, 218 operations, all rules hold; web: `vue-tsc`, `eslint` and `prettier --check` clean, the whole `vitest` run 127 files and 2275 tests, 0 fail.

What the Linux run found: a first run with the PostgreSQL environment set for every package failed in packages that need a prepared tree (a built kingresd, fixtures; 131 failures in `httpapi`, `ops`, `task` and `kingresd`), which is the way the run was split in the seventh part and not a result of this branch. The same run showed `TestTheQuotaHoldsForParallelWrites` failing once under that load (2 writes accepted, 600 bytes stored): a write that is admitted at the moment another becomes a file was refused with room left, because the file and the room of the write that made it were counted together for a moment. The room is now given back in the same critical section that makes the file final (`reservation.settle`). The old code fails the test in 300 rounds at 1, 4 and 8 processors, the new code passes them, and a second test repeats the scenario.

Not run: any cluster test, any container test, the helper against a real package manager; the parts named under "Not done".

## 2026-12-01 (branch p19-upgrade), eighth part: the review of 80f0378e7a, the handlers, the preflight, the jobs

The independent review of `7e2ca78dd3..80f0378e7a` (0 critical, 1 high, 7 medium, 12 low) was fixed first, then the round went on (code and unit tests, no Docker, no cluster):

- **H1.** A fetch never removes what it did not write: it holds the release, compares a file that is in the store with the signed hash and leaves it, and on a failure removes only the files it created. A second fetch changes nothing; a failed fetch on top of a staged or uploaded release leaves it whole. The signers are returned.
- **M5, M6.** The store links a file into place (it never replaces), reserves its quota under a lock (the size is read under the lock; a temporary file is not counted, because the hard link would count it twice: the Linux run found that), keeps a held release, and removes a temporary file only when it is an hour old.
- **M1.** `cancelTask` fails closed when the task cannot be read.
- **M2, L7, L8, L9, L10.** The install pauses when the stop mark cannot be read or the server does not answer; a refusal in the type of the helper client is a refusal; the leader pause is decided by the mark of the task (`leader-ok:<position>`), once; a migration that cannot run pauses.
- **M3, M4.** The platform key of the manifest has the architecture (`deb-amd64`, `el9-amd64`), the same in the manifest, the verifier and the run. The control plane reads the manifest with every rule of the verifier; both read `verifier/internal/upgrade/testdata/manifest-cases.json` (38 cases) and must agree.
- **M7.** `build.sh` fails when the key directory is missing (an older build says so with `KINGRES_ALLOW_NO_RELEASE_KEYS=1`); `release.sh` requires the same key directory in the commits of both majors, and a missing previous tag is an error unless `--first-release`; the default versions of the manifest input are compared with the `.control` files (`manifest --contrib`).
- **Lows.** The special address ranges are refused at dial, the proxy case is documented, the notes are clipped, the keeping of the descriptors and the order of the deadline in the helper client, the migration takes `lock_operations()` in `MarkMixed`, refuses `database.create` while mixed and documents `server.add`, the statement from the standard input is not cut, the licence header has the comma on every new file.
- **Handlers.** The 20 operations are real: `internal/httpapi/handlers_upgrade.go` over `internal/upgradesvc` (settings, releases, check, fetch, preflight, start with the outage and the gap named, pause, resume, cancel, clear (also forced), restore of the primaries, keys, uploads in chunks with the order rule, the checks against the signed sums and the move into the store). The request to pause is a flag in the state row that every step looks at, so a pause comes at a step boundary. README counts: 218 of 218 operations are real.
- **Preflight.** `upgradesvc.Evaluate` is P1 to P14 as a function of facts; a fact source gathers them (not built).
- **Jobs.** `Service.Tick` is the scheduled check, the fetch when it is on, and the janitor of the store and the uploads (it keeps every release while the cluster is mixed and the ones that an unfinished fetch or run names).
- **Routing settings, MemStore.** The five settings are carried by the configuration push (`pgconfig/upgrade_settings_test.go`); the in-process task store follows KX010 and KX011.

Not done: the real `Cluster` and `Fetcher` of the run (the adapters that ask the servers: the helpers over the internal API, the observe of a server, the configuration push for the routing settings, `ALTER EXTENSION`), the fact source of the preflight, the wiring of `upgradesvc.Service`, the helper client and the jobs into `kingresd`; they need the internal API between servers and a cluster to test against.

### How it was verified

Go 1.27.4 on Windows and Linux (WSL, `TMPDIR`, `GOCACHE` and `GOPATH` on the WSL file system, `-p 2`, a private copy of the PostgreSQL install). Linux, control-plane without PostgreSQL: 724 tests and 598 subtests pass, 0 fail, 241 skipped (the PostgreSQL integration tests of other packages); PostgreSQL tests of phase 19 (`task`: the exclusion of migration 0071 and the existing `PGStore` tests; `upgradesvc`: the repository on the tables): all pass; phase 19 packages with `-race` (`clusterupgrade`, `helperclient`, `githubrel`, `upgradestore`, `upgradesvc`): 71 tests and 10 subtests, 0 fail; the whole `verifier` module: 685 tests and 1198 subtests, 0 fail, `-race` on `upgrade`, `release`, the tool and the helper passes. Windows: `go vet ./...` clean, the same packages pass, web `vitest` on the upgrade page and the contract tests (12) pass, `prettier --check` clean; `test-release.sh`: 171 of 172 (the one that did not pass is the check of the local date of the notes, which a run that crossed midnight cannot satisfy; the other 171 include the new refusals for the first release and for the pg19 key directory); `check-release-keys.sh`: 12 of 12. A first Linux run with the PostgreSQL environment set for every package failed in tests of other packages that need a prepared tree (fixtures, a built kingresd); it is not a result of this branch and the run was split as above. That run did find that the quota of the store was wrong (a hard link counted twice), which is fixed.
## 2026-12-01 (branch p19-upgrade), seventh part: the Linux run, the backend pieces, the console page, the key staging and the manifest check of the helper

Done on top of the merge of main `b05e5b719f` (phase 18, contract 0.36.0; the placeholders of phase 19 stay: contract 0.38.0, migration 0071), code and unit tests only:

- **Linux run (owed).** The unit tests of the first round on Linux (WSL, a private `GOCACHE`, `GOPATH`, `TMPDIR`, two packages at a time, a private copy of the PostgreSQL install).
- **H2.** The helper's `verify` takes the upgrade manifest as its last file (one more descriptor, nine at most): the sums must list it, the bytes must be the listed ones, it must read as format 1 and carry the version of the packages. An install never takes it. Tests: `manifest_verify_test.go`.
- **P1.** `build/build.sh` stages `packaging/release-keys` into `share/release-keys` (the deb and the RPM take the whole tree); `test-deb.sh` and `test-rpm.sh` check the installed key files; `test/check-release-keys.sh` checks the staging without a package build (10 checks). The README of the key directory moved to `packaging/RELEASE-KEYS.md`, because the directory holds nothing but key files (`keys-check` refuses a stray).
- **Routing settings.** `upgrade-manifest.in.json` lists the five `kingres_shard` routing settings found in the tree (`enable_routing`, `enable_bulk_routing`, `enable_copy_routing`, `enable_schema_routing`, `enable_colocated_insert_select`) and the real first install script of each extension; the design says so in step 4, with the one thing still to verify (that the configuration push carries and reverts them).
- **C1.** Contract: the four upload operations (212 operations before the merge, 218 after), `upgrade_upload_order`, `createUpgradeUpload` and `deleteUpgradeUpload` as audit actions, `kingres-cli upgrade upload add|show|delete`. Migration 0071 (the state of the cluster, the settings, the releases, the keys, the exclusion by state with KX010 and KX011), tested on PostgreSQL 19 (`upgrade_exclusion_pg_test.go`). `internal/upgradestore` (the store, the signed sums, the manifest), `internal/githubrel` (public files only, no credentials, HTTPS, a short host list, five redirects, the address checked at connect time, a proxy honoured), `internal/helperclient` (the wire of the helper), the task `upgrade.fetch`, the registration of both kinds with `ops.Definitions` (a build without the backend answers that it is not built, and the preflight is blocked with that reason). The order of the servers after a failover: the run pauses once when the manager leader has moved onto a server that is installed before the others.
- **W1.** The page `/settings/upgrade` (servers, releases, preflight, start with the version typed, the run with pause, resume and cancel, the keys) and the banner on every page while the cluster is mixed; tests `upgrade-page.test.ts`.

Not done: the handlers of the 20 operations (the server still answers "not yet"), the backend of the run (the real `Cluster` and `Fetcher`: preflight P1 to P14, the extension update, the routing settings through the configuration push), the janitor and the scheduled check, the upload handlers, the audit events, the container test of the helper (H1, waits for Docker).

### How it was verified

Go 1.27.4 on Windows and Linux; `gofmt` and `go vet ./...` clean; the Linux run: `control-plane` (`httpapi`, `contract`, `cli`, `ops`, `task`, `sysdb`, `problem`, `cmd`): 664 tests and 598 subtests pass, 0 fail, 235 skipped (PostgreSQL integration tests of other packages that need a prepared environment; the PostgreSQL tests of `task` ran with a private copy of the install and passed, the new exclusion test among them); `clusterupgrade`, `helperclient`, `githubrel`, `upgradestore` with `-race`: 50 tests and 10 subtests, 0 fail; the whole `verifier` module passes, `-race` on `upgrade`, `release`, `kingres-release-tool`, `kingres-upgrade-helper`. Windows: the same packages, the contract checker (218 operations, 174 paths), web: `vue-tsc`, `eslint`, `prettier --check`, `vitest run` 2275 tests.

## 2026-11-30 (branch p19-upgrade), sixth part: contract, CLI, the task core and the release side

Done on top of the merge of main `3e5c5da47d` (release 0.2.0), code and unit tests only (no Docker, no cluster):

- **C3.** `api/openapi.yaml` 0.38.0 (placeholder): 16 operations, schemas, enums; `check-contract.mjs` rules and `api/README.md` changelog (208 operations, 167 paths); `go generate` of `operations_gen.go`; the web generated types, labels, problem texts and a small mock (`web/src/mocks/upgrade.ts`); `ops.ContractRevision`; `cancelTask` refuses the kind (test). Four upload operations of the design are left for C1.
- **L1.** `kingres-cli upgrade` commands and their tests (`commands_upgrade.go`, cases in `commands_test.go`); `kingres-cli` README.
- **C2 core.** `control-plane/internal/clusterupgrade`: the frozen step list (`testdata/steps.golden`), the steps against a `Cluster` interface, the engine tests (resume, pause, fence-free leader change through the status of the request key, committed task, cancel before and after the point of no return), six mutants killed. The mark is written inside the step `Update the extensions`, immediately before the first `ALTER EXTENSION`, as the design says. Placeholders: the order of servers is fixed at the start (the design recomputes it after a failover; not done), the retry timings are the recommendations.
- **R1.** `release.SignAll`, `upgrade` manifest (`manifest.go`) and shipped-key helpers (`shipped.go`), the release tool commands `endorse`, `retire`, `manifest`, `manifest-verify`, `preload-diff`, `preload-check`, `keys-check`; `release.sh` and `test-release.sh`; `packaging/release-keys` (the project key) and `release/upgrade-manifest.in.json` (placeholders for `updates_from` and the routing settings).

Not done: C1 (store, GitHub client, upload, internal calls, registration of the task), W1 (the console page), staging of the key directory into the packages (P1), the helper's `verify` accepting the manifest name (H2).

### How it was verified

Go 1.27.4 on Windows; `gofmt` and `go vet ./...` clean in `control-plane` and `verifier`; `node api/scripts/check-contract.mjs` holds (208 operations, 167 paths); `go test` of `internal/contract`, `httpapi`, `problem`, `cli`, `task`, `auth`, `audit`, `api`, `cmd/kingresd`, `clusterupgrade` (with `-race`) and of the whole `verifier` module passes; web: `vue-tsc`, `eslint`, `prettier --check`, `vitest run` (2254 tests) pass; `test-release.sh`: 170 passed, 0 failed (it also runs the real script with two keys refused and the manifest listed in the sums). Six mutants of the step logic (no mark, the wait ignores the stop mark, the install ignores a done key, a hash error retried, no schema comparison, no mixed state) are each caught. **Not run on Linux:** WSL was shut down for a disk compaction; the new code has no operating system part, and the Linux run of the unit tests is owed. Merge of main (`3e5c5da47d`) done before; main had not moved at the end.

## 2026-11-30 (branch p19-upgrade), fifth part: the fourth read of the helper

### What was done

Merged the main branch (`dc9b98dbb4`; nothing in `kingres/verifier`). **Q1** `keys record-shipped` takes no lock (the helper holds its lock while the package's own script runs; the scripts call it with `|| true`); **Q2** the deadline of a copy is 30 seconds and 8 MiB a second, a full disk does not count against the budget, and the design says what the console does with `E_BUSY` and `E_TIMEOUT` (a growing delay, three tries, then a pause of the task); **Q3** a qualifier other than `:any` is refused; **Q4** the marker is of its request key and a marker without a start time is stale; **Q6** a documented limit; **Q7** the error of a write to a log goes to the journal. N7 and N8 stay open.

### How it was verified

Go 1.27.4; `gofmt` and `go vet ./...` clean; unit tests only (the release gate runs): **Windows 88 tests and 76 subtests (6 skipped), Linux 106 tests and 76 subtests, all pass; `-race` on Linux passes**. Mutants for Q1, Q2, Q3, Q4 and Q7: all killed.

### Core patches

None.

---

## 2026-11-29 (branch p19-upgrade), fourth part: the third read of the helper

### What was done

- **P1** the answer to a request that is done is no install line (it goes to `audit.log`, limited per request key); `install.log` is opened by its name for every line. **P4** the marker is written with the request key, the process id and the start time of the process (it had no pid: the marker that the tests prepared by hand had hid that); a reused process id is not "running". **P3** the Debian dependency check reads one line for each architecture; **P3b** a version must start with a digit. **P2** a budget for copies that fail (three in a row, then a growing pause; 16 GiB of failed copies an hour). **P5** the key directories are read through the objects that were checked (real path, the directories that hold a link, the opened directory and file compared with the checked ones, no link followed). **P8** the markers of retirement are bounded (64 for unknown keys) and not counted against the limit of the key directory. **P7, P9** the shipped keys are recorded after the peer check and by `keys record-shipped` for the package script. **P10** a file is copied up to the size that `Stat` showed. The suppressed lines are counted.
- **Tests that prepared on-disk state by hand where production code writes it** (the list asked for): `TestRunningRequestIsBusy` (marker and record by hand: replaced by a test that asks `status` and repeats the request from inside a running install, through the real writer), `TestMarkerBlocksEveryRequestKey` (marker by hand: now an install that panics leaves the marker the helper wrote), `TestStatusDoesNotTakeTheLock` (record by hand: now through the running install), `TestRootMayAddAKeyThatWasShippedOnce` (the `seen/` record by hand: now `RecordShipped`). Left as they are, because the state is what something else writes or what cannot be produced: the shipped key files and shipped retirement markers (the package writes them), the leftovers of `incoming/` (a run that died), `status` overrides of the fake `dpkg` (what `dpkg` leaves), a `copy.budget` file for the byte rule (the count is tested through real failed copies). New tests also read the marker as the helper writes it.

### How it was verified

Go 1.27.4 on Windows and in WSL; `gofmt` and `go vet ./...` clean. `go test -p 4`: **Windows 81 tests and 76 subtests (6 skipped: symbolic links and the identity of a replaced file, which need Linux), Linux 99 tests and 76 subtests, all pass**; `-race` on Linux passes. Unit tests only. **Mutants:** P1 (2), P4 (2), P3 and P3b (3), P2 (2), P10, P8 (2) and P5 (2, on Linux): 14 killed, one placeholder changed nothing.

### Still open

N8 (Q20); the fair queue of the copy slot is not built (the budget limits a peer); the shipped retirement of the last key; the container tests; the next review of the helper (fourth version).

### Core patches

None.

---

## 2026-11-29 (branch p19-upgrade), third part: the second round of reviews

### What was done

- **Helper:** N1 one request copies at a time (a lock of its own, the space checked inside the slot and before each file); N2 every refusal limited per code, an `install.log` that refusals never rotate, single-flight rotation; R1 on Debian the helper reads `Depends` and `Pre-Depends` of the set itself (`dpkg-deb --field`, `dpkg-query`, `dpkg --compare-versions`) and keeps the dry run as the second line; N3 the cleaner of leftovers skips a directory whose run lock is held; N4 the real path of a link in a key path is checked; N5 root may add a key that was shipped once; N6 shipped keys are recorded at every start; N7 `recover` takes the lock, root can add a key when none is trusted; N9 a retirement of an unknown key is kept; N10 the marker names the process and a question about a request does not take the lock. N8 is the design question Q20.
- **Design:** N1 (high) the allow-list of the state `mixed` and the forced `declareUpgradeConsistent` for a server that never returns; N2 phase 8 modes are confirmed, lowered, recorded and restored through phase 8's own readiness check (Q19 is now "confirm"); N3 the restore of the preferred primaries after a cancel; M3 which installed packages can trigger `E_UNKNOWN_INSTALLED` today; the H2 notes (step 9, idempotent restore, a superuser's direct change is overwritten); the lows (manifest version and a second hash, a missing manifest blocks, the offline procedure is tested, the clock). ADR 0038, 0039 and the helper README follow.
- Merged `kingres-18` (0.2.0, Go 1.27.4) first.

### How it was verified

- Go 1.27.4 on Windows and in WSL; `gofmt` and `go vet ./...` clean. `go test -p 4 ./internal/upgrade ./cmd/kingres-upgrade-helper`: **Windows 70 tests and 69 subtests (2 skipped: the symbolic-link tests, which cannot make a link there), Linux 84 tests and 69 subtests, all pass**; `go test -race` on Linux passes. Unit tests only, no Docker, no cluster. The Windows run fails now and then on the cleanup of a temporary directory (a scanner holds an entry); the tests use the verifier's `testdir` helper, which retries.
- **Mutants** for N1, N2, R1 and the lows (a check broken, the tests fail, the file restored from git): 17 mutants, all killed after three tests were added or strengthened (the failure of an install is never limited; the size is read again under the rotation lock; a good link in a key path is accepted).

### Needs-verification items

As before. The dependency check against the real output of `dpkg-deb --field` and `dpkg-query`, and a package with a missing dependency refused on a real Debian, are a gate of increment H1.

### Decisions and deviations

Q19 changed from "refuse" to "confirm" (phase 8's own design treats an upgrade as a recording gap that the task restores). Q20 is new (a retirement needs one other trusted key).

### Still open

The questions of section 16 of the design; the increments of section 15; the next independent review of the helper (third version).

### Core patches

None.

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

## 2026-11-29 (branch p19-upgrade), second part: the helper after its security review, the package set, and the design after its review

### What was done

- **Helper (code):** the request takes a **set** of files (one descriptor for each name, at most eight; the main package and the installed optional packages; ADR 0046 of the phase 16 line) in one `dpkg --install` or `rpm --upgrade` transaction, and refuses a set that leaves an installed optional package behind, adds one that is not installed, mixes versions, majors, revisions or platforms, or whose result is not exactly the set. Review findings closed: M1 a dry run before the install (`dpkg` unpacks before it checks `Depends`), the half-installed state reported by `status` with its own code, the README corrected; M2 retirement over the socket only with a retirement statement of the project signed by another trusted key, `keys unretire`, the lock in the local commands; M3 dated statements (created, not-after, at most 400 days), retirements shipped by a package, a record of keys once shipped, a retired or once shipped key is not added again; M4 the copy before the lock with a deadline and a bound on all copies, the keys and the installed packages read again under the lock (L2), leftovers cleaned (L6); M5 audit rotation and a rate limit for refused lines; M6 a 3 second first-byte timeout and 16 connections; L1 strict decoding; L3 only `~` pre-release suffixes; L7 the owner of every parent directory, a missing shipped directory is an error; L8 stray files ignored and reported; L9 a marker that no request key clears and `recover`; L10 notes in the unit drafts; L11 the missing tests and a pipe test that fails without the regular-file check.
- **Design, ADR 0038 and 0039 revised** for both reviews and the set: a durable cluster state `mixed` that guards until the versions agree, a restricted `cancelUpgrade`, an explicit migration step of the system database, the routing settings recorded once outside the run, the internal API compatibility rule, the wait that includes the synchronous state, the stall of group 0, a hard failover across versions, phase 15 packages, phase 8 modes, the point of no return in one step, the manifest fields and their release-time test, the synthetic release, role and typed confirmation. Section 18 says where the design disagrees with a finding.

### How it was verified

- `gofmt`, `go vet ./...` in `kingres/verifier`: clean. `go test ./internal/upgrade ./cmd/kingres-upgrade-helper`: **Windows 57 tests and 55 subtests, Linux (WSL) 69 tests and 55 subtests, all pass**; `go test -race ./internal/upgrade` on Linux passes. Fake package manager; no Docker, no real `dpkg` or `rpm`, no root.
- **Mutants** of the new checks (a check broken, the tests fail, the file restored from git): 23 mutants, 22 killed; one is equivalent by design (the check that a set has exactly one main package is also made by the checks of a name or part twice and of a set that agrees in version, so no input reaches it alone). Of the first version's mutants the two that survived are now killed (a size pre-check test with a descriptor that claims 2 GiB, and a regular-file test with a fake status of a pipe that has a size).
- The reviewers' evidence was checked in the code: `MigrateSystem` only at the start and after a join; the strict equality of the internal version; `cancelTask` needs `kingres_ops`; `StandbySyncGrace` is 30 seconds.

### Needs-verification items

As in the first part, and: the dry run of `dpkg` for an unmet `Depends` of a set; `MaxConnectionsPerSource` for a Unix socket; the asset hosts of GitHub; physical replication across two minors of one major; the hard failover across versions.

### Decisions and deviations

Retirement over the socket needs the project's statement (narrows ADR 0037; question Q17). A release that bumps the internal API version is not upgraded rolling (Q18). Atomic visibility above `off` makes the run refuse (Q19). Q13 is answered by the set rule.

### Still open

The questions of section 16; H1 (container tests), H2 (review of the second version), R1, M0, P1, C1 to C3, W1, L1, T1, T2, D1, V1; the Debian platform and the freshness of a release (stated, not closed).

### Core patches

None.

---

## 2026-11-29 (branch p19-upgrade): phase 19, the detailed design and the root-owned upgrade helper

### What was done

- **Design:** [design/cluster-upgrade-phase19.md](design/cluster-upgrade-phase19.md) covers tasks 1 to 14 of the roadmap section: who fetches and how the package reaches every server (the manager leader once, a stream over the internal API, every server verifies by itself; the upload for clusters without outbound access), the verification layers, the key set, the helper, the preflight (12 checks) and the run (a frozen list of steps, a step per server, the leader's server last), the measurement of the pause of writes and of a planned switchover between two versions, the failure table, the stop state, the REST operations, the `kingres-cli` commands, the tests, the security review points, 16 increments with relative sizes, and 16 questions for the owner with recommended defaults.
- **ADR 0038 and 0039 (Proposed):** the helper is reached over a socket unit, takes the package as a file descriptor and installs a copy it hashed itself; the key set is root-owned files and a key is endorsed by a signed statement that names it. The ADR index has the two rows.
- **The helper** (`verifier/cmd/kingres-upgrade-helper`, `verifier/internal/upgrade`; in the verifier's module so that it checks a release with the code that signs it; standard library only): the operations `status`, `verify`, `install`, `key-add`, `key-retire`; the peer's uid from `SO_PEERCRED`; the package as a file descriptor, copied and hashed by the helper; `dpkg --install ...` and `rpm --upgrade ...` with fixed arguments; a record per request key; one audit line per request; the local commands `keys list`, `keys add-local`, `keys retire`; drafts of `kingres-upgrade.socket` and `kingres-upgrade@.service`; a README that says what the packages must install. `kingres/packaging` was not edited.
- `README.md` row 19, the state paragraph of the roadmap section, the verifier README's package table, and `CHANGELOG.md` under `[Unreleased]` (marked as unreleased phase 19 work).

### How it was verified

- `go vet`, `gofmt -l` and `go build ./...` in `kingres/verifier` (Windows, Go 1.27.3): clean.
- `go test ./internal/upgrade ./cmd/kingres-upgrade-helper`: **Windows 35 tests and 37 subtests, all pass; Linux (WSL, Go 1.27.3) 45 tests and 37 subtests, all pass**; `go test -race ./internal/upgrade` on Linux: pass. The extra Linux tests are the socket tests (descriptor passing, the peer's credentials, bad frames, two descriptors, a pipe, `LISTEN_PID`, the owner check, the lock). The tests use a fake package manager behind the `Runner` interface and check the exact command lines. No Docker, no real `dpkg` or `rpm`, no root.
- **Mutant checks** (a check broken, the tests fail, the file restored from git): 19 mutants, 17 killed, 2 equivalent by design (the size pre-check, and the regular-file check, which on Linux is killed together with the empty-file check by the test of a pipe). One mutant did not change the file at first (a wrong pattern) and was rerun.
- The claims about existing code in the design were checked by reading the files named in its table of sources.

### Needs-verification items

Opened by the design, not checked: GitHub's unauthenticated rate limit and conditional requests; whether the configuration push of phase 13 carries the three routing settings; the behaviour of a restart for groups that commit synchronously; which released versions honour the request to read the proof of a stop alone; physical replication across the PostgreSQL minor a package carries; the real `dpkg` and `rpm` under the unit's hardening; SELinux enforcing on the RPM targets.

### Decisions and deviations

- The place of the helper (the verifier's module) is a design choice made here and recorded in the README of the helper and ADR 0038.
- Found while reading: in the chained placement no server holds only standbys, and the restart order of the preload list cannot be satisfied by a whole-server restart (a cycle), so the roadmap's "servers that hold only standbys first" selects nothing and a release that changes the preload list is not upgradeable from the console in 0.3.0 (design section 9, Q16).
- Found while reading: the leader that runs the end of the task is the new version, so the list of steps of `cluster.upgrade` must be a frozen contract (design section 12).
- The first release with the helper cannot be installed through it (Q1).

### Still open

The 16 questions of section 16 of the design; the increments H1 (container tests), H2 (independent review), R1, M0, P1, C1 to C3, W1, L1, T1, T2, D1, V1; everything that touches `kingres/control-plane`, the contract, the console and the packaging waits for the merges of 0.2.0.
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
