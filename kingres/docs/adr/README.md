<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Architecture decision records

An ADR records one decision: the context, the decision, its consequences and the alternatives that were rejected. The design itself is in [../architecture.md](../architecture.md); ADRs record that a recommendation in it has become a decision, and why. The rules for what goes where are in [../dev/documentation.md](../dev/documentation.md).

## Index

| ADR | Title | Status | Date | Open decision # |
|---|---|---|---|---|
| [0001](0001-thin-fork-with-extensions.md) | Thin fork with minimal core patches; logic in extensions | Accepted | 2026-11-14 | - |
| [0002](0002-base-on-postgresql-18.md) | Base on PostgreSQL 18 (`REL_18_7`), rebase to 19 later | Accepted | 2026-11-14 | 1 |
| [0003](0003-single-repository-layout.md) | Single repository layout | Accepted | 2026-11-14 | 2 (partly) |
| [0004](0004-postgresql-license-no-citus-code.md) | PostgreSQL License; no Citus code | Superseded by 0024 in its choice of licence | 2026-11-14 | 3 |
| [0005](0005-wsl2-build-environment.md) | WSL2 as the build environment | Accepted | 2026-11-14 | 4 |
| [0006](0006-sharding-mvp-first.md) | Sharding MVP first | Accepted | 2026-11-14 | 5 |
| [0007](0007-fixed-hash-buckets.md) | Fixed hash buckets (default 128; the decision text says 1024, see the note in the ADR) | Accepted | 2026-11-14 | - |
| [0008](0008-map-group-source-of-truth.md) | Map group in PostgreSQL is the source of truth; etcd only for leader election | Accepted; the Patroni and etcd parts are superseded by 0021 and 0018 | 2026-11-14 | - |
| [0009](0009-two-phase-commit-no-global-snapshot.md) | 2PC without a global snapshot at first | Accepted | 2026-11-14 | - |
| [0010](0010-writes-on-any-node.md) | Writes on any node: a primary per server and a router in the agent; no conflict-resolving multi-master | Accepted | 2026-11-14 | - |
| [0011](0011-replica-count-per-cluster.md) | Replica count per cluster, durability per database | Accepted | 2026-11-14 | 6 |
| [0012](0012-patroni-bundled-failover.md) | Patroni bundled as the failover engine | Superseded by 0021 | 2026-11-14 | 7 |
| [0013](0013-ledger-tables-and-anchoring-first.md) | Ledger tables and external anchoring first; consensus only with a consortium use case | Accepted | 2026-11-14 | 8 |
| [0014](0014-one-package-panel-on-every-node.md) | One package and a panel on every node | Accepted | 2026-11-14 | 9 (first OS) |
| [0015](0015-panel-accounts-are-postgresql-roles.md) | Panel accounts are PostgreSQL roles | Accepted | 2026-11-14 | 10 |
| [0016](0016-go-backend-react-frontend-openapi-first.md) | Go backend and React/TypeScript frontend, OpenAPI first | Accepted; frontend framework superseded by 0017 | 2026-11-14 | - |
| [0017](0017-vue-for-the-web-panel.md) | Vue for the web panel | Accepted | 2026-11-14 | Supersedes the frontend framework of 0016 |
| [0018](0018-manager-leader-follows-the-map-group-primary.md) | The manager leader is the server of the map group primary | Accepted | 2026-11-14 | - |
| [0019](0019-cluster-state-in-a-system-database.md) | Control-plane state lives in a system database with embedded migrations | Accepted | 2026-11-14 | - |
| [0020](0020-no-bundled-metrics-store.md) | No bundled metrics store; kingresd samples and exports metrics itself | Accepted | 2026-11-14 | - |
| [0021](0021-failover-in-kingresd.md) | Failover is part of kingresd, with leases; Patroni and etcd are not bundled | Accepted | 2026-11-14 | Supersedes 0012 and the Patroni and etcd parts of 0008 |
| [0022](0022-the-complete-scan-stays.md) | The row-moving distributed scan stays as the path that answers every query | Accepted | 2026-11-15 | - |
| [0023](0023-one-extension-source-for-several-majors.md) | One source of every extension builds against each supported PostgreSQL major (18 and 19) | Accepted | 2026-11-15 | 1 (extends 0002) |
| [0024](0024-agpl-for-kingresdb-code.md) | KingresDB's own code is licensed under the GNU Affero General Public License, version 3 | Accepted | 2026-11-15 | 3 (supersedes 0004) |
| [0025](0025-restore-of-the-system-database-is-accepted-by-an-operator.md) | A restored system database is accepted by an operator, and the acceptance is a signed event | Accepted | 2026-11-23 | - |
| [0026](0026-the-candidate-of-the-map-group-receives-the-proof-of-the-operators-session.md) | The candidate of a map group failover receives the proof of the operator's session | Accepted | 2026-11-23 | - |
| [0027](0027-transfers-are-staged-encrypted-files-run-as-the-requesting-role.md) | Exports are staged encrypted files, and transfers run as the role that asked | Accepted | 2026-11-23 | - |
| [0028](0028-ledger-tables-are-carried-as-data-and-restart-their-chain.md) | Ledger tables are carried as data, and the imported ledger starts a new chain | Accepted | 2026-11-22 | - |
| [0029](0029-third-party-extensions-come-from-a-registry-and-are-installed-cluster-wide.md) | Third-party extensions come from a registry and are installed cluster-wide, in one transaction | Accepted | 2026-11-23 | - |
| [0030](0030-atomic-visibility-by-validated-snapshots.md) | Atomic visibility of distributed transactions by validating ordinary snapshots against durable per-participant evidence | Proposed | 2026-11-28 | - (would supersede 0009 in part) |
| [0031](0031-what-atomic-visibility-guarantees-and-what-it-does-not.md) | What atomic visibility guarantees, and what it does not | Proposed | 2026-11-28 | - |
| [0032](0032-phase-8-makes-no-core-patch.md) | Phase 8 makes no core patch; the hook design is a rejected alternative | Proposed | 2026-11-28 | - |
| [0033](0033-multi-node-ledger-witnesses-then-a-bft-notary-of-checkpoints.md) | The multi-node ledger is witnesses and a BFT notary of checkpoints, in one release; no Raft, no replicated SQL | Proposed | 2026-11-28 | 8 (extends 0013) |
| [0034](0034-phase-8-is-off-by-default-staged-and-has-a-kill-switch.md) | Phase 8 is off by default, staged, has a kill switch, and ships as one release with both parts | Proposed | 2026-11-28 | - |
| [0035](0035-a-cluster-upgrade-takes-its-package-from-github-releases-or-an-upload-and-starts-only-at-an-administrators-request.md) | A cluster upgrade takes its package from the GitHub releases of the project, or from an upload, and starts only at an administrator's request | Accepted | 2026-11-29 | - |
| [0036](0036-a-root-owned-helper-installs-only-packages-signed-by-a-trusted-release-key.md) | A small root-owned helper installs packages, and only packages signed by a trusted release key | Accepted | 2026-11-29 | - |
| [0037](0037-the-cluster-trusts-a-set-of-release-keys-rotated-in-the-standard-way-and-added-by-an-administrator.md) | The cluster trusts a set of release keys, rotated in the standard way and added by an administrator | Accepted | 2026-11-29 | - |
| [0038](0038-the-upgrade-helper-takes-the-package-as-a-file-descriptor-on-a-unix-socket-and-installs-its-own-copy.md) | The upgrade helper is reached over a Unix socket, takes the packages of a set as file descriptors, and installs copies that it made and hashed itself | Proposed | 2026-11-29 | - |
| [0039](0039-the-key-set-is-files-owned-by-root-and-a-key-is-endorsed-by-a-signed-statement.md) | The key set is files owned by root, and a key is endorsed or retired by a signed statement that names it and expires | Proposed | 2026-11-29 | - |
| [0041](0041-the-released-packages-switch-on-gssapi-ldap-pam-pl-python-pl-perl-and-jit.md) | The released packages switch on GSSAPI, LDAP, PAM, PL/Python, PL/Perl and JIT; PL/Tcl and NLS only on request | Accepted | 2026-11-29 | - |
| [0042](0042-authentication-in-the-main-package-languages-and-jit-as-optional-packages-and-kingres-dev-separate.md) | Authentication is in the main package; each language and JIT are optional packages of the same version; `kingres-dev` is separate | Accepted | 2026-11-29 | - |
| [0043](0043-the-authentication-libraries-become-hard-dependencies-after-their-size-and-dependencies-are-measured.md) | The authentication libraries become hard dependencies of the main package after their size and dependencies are measured; an unusual figure goes back to the owner | Accepted | 2026-11-29 | - |
| [0044](0044-untrusted-languages-are-registry-entries-that-need-their-package-and-are-audited.md) | Untrusted languages are registry entries that need their package and are audited | Accepted | 2026-11-30 | - |
| [0045](0045-every-server-of-a-cluster-has-the-same-package-set-and-a-difference-is-an-alert.md) | Every server of a cluster has the same set of optional packages, and a difference is reported by `kingresd` | Accepted | 2026-11-30 | - |
| [0046](0046-the-unit-of-a-package-installation-is-a-set-and-phase-19s-helper-must-take-one.md) | The unit of a package installation is a set, and the upgrade helper of phase 19 must take one | Accepted | 2026-11-30 | - |
| [0047](0047-tables-are-kept-in-memory-by-warming-them-and-the-feature-is-off-until-an-administrator-switches-it-on.md) | Tables are kept in memory by warming them, and the feature is off until an administrator switches it on | Accepted | 2026-11-29 | - |
| [0048](0048-the-mark-of-a-warm-table-is-a-policy-in-the-system-database-of-the-control-plane.md) | The mark of a warm table is a policy in the system database of the control plane | Accepted | 2026-11-29 | - |
| [0049](0049-a-memory-calculator-bounds-the-shared-buffers-of-a-server-by-a-ceiling-of-its-physical-memory.md) | A memory calculator bounds the shared buffers of a server by a ceiling of its physical memory | Accepted | 2026-11-29 | - |
| [0050](0050-kingresd-prepares-the-wal-directory-itself-with-cap-chown-below-a-fixed-list-of-mount-roots.md) | kingresd prepares the WAL directory itself, with `CAP_CHOWN`, below a fixed list of mount roots | Superseded by 0051 | 2026-11-29 | - |
| [0051](0051-the-wal-of-a-server-lives-below-one-fixed-root-and-the-service-gets-no-new-access.md) | The WAL of a server lives below one fixed root, and the service gets no new access | Accepted | 2026-11-29 | Supersedes 0050 |
| [0052](0052-backups-are-made-with-postgresql-incremental-backup-and-a-wal-archive-managed-by-kingresd.md) | Backups are made with PostgreSQL's incremental backup and a WAL archive managed by kingresd | Accepted | 2026-11-30 | - |
| [0053](0053-kingresdb-on-kubernetes-is-a-helm-chart-and-an-operator-that-leave-failover-to-kingresd.md) | KingresDB on Kubernetes is a Helm chart and an operator that leave failover to kingresd | Accepted | 2026-11-30 | - |
| [0054](0054-a-clone-or-snapshot-of-a-database-closes-its-source-briefly-and-a-database-with-the-ledger-is-refused.md) | A clone or snapshot of a database closes its source briefly, and a database with the ledger is refused | Accepted | 2026-11-30 | - |
| [0055](0055-a-live-transfer-is-applied-by-kingresd-through-the-router-and-the-outgoing-direction-is-pushed-first.md) | A live transfer is applied by kingresd through the router, and the outgoing direction is pushed first | Accepted | 2026-11-30 | - |
| [0056](0056-benchmarks-are-published-only-from-rented-dedicated-machines-and-chaos-runs-under-a-hard-disk-budget-on-the-laptop.md) | Benchmarks are published only from rented dedicated machines, and chaos runs under a hard disk budget on the laptop | Accepted | 2026-11-30 | - |
| [0057](0057-the-release-plan-after-0-2-0.md) | The release plan after 0.2.0: 0.2.1 carries phase 18 task 1; 0.3.0 carries phases 16, 19, 20 and 21; then phase 22, 23 and 24; phase 17 last | Accepted; its plan after 0.3.0 is superseded by 0058 | 2026-11-30 | - |
| [0058](0058-release-0-4-0-carries-phases-22-23-24-and-17.md) | Release 0.4.0 carries phases 22, 23, 24 and 17, in this order, phase 17 last and before the release | Accepted | 2026-11-30 | Supersedes the plan after 0.3.0 of 0057 |
| [0059](0059-the-server-checks-its-own-anchors-and-audits-its-own-publication-and-says-what-that-does-not-prove.md) | The server checks its own anchors and audits its own publication, and says what that does not prove | Proposed | 2026-11-29 | - |
| [0060](0060-a-vanished-server-is-failed-over-like-a-crashed-one-and-the-fix-ships-in-0-2-2.md) | A vanished server is failed over like a crashed one, and the fix ships in a patch release 0.2.2 | Accepted | 2026-12-02 | - |
| [0061](0061-a-failover-that-paused-for-a-connection-is-repeated-by-the-leader.md) | A failover that paused only because a node could not be reached is repeated by the leader | Accepted | 2026-12-04 | - |
| [0062](0062-the-stored-ldap-bind-password-is-held-out-of-0-3-0.md) | The stored LDAP bind password is held out of 0.3.0 (lifted in 0.3.1 by the hook library) | Accepted | 2026-12-04 | - |
| [0063](0063-change-data-capture-is-one-release-for-six-sources-with-a-bundled-java-runtime-and-a-cutover-for-every-source.md) | Change data capture is one release for six sources, with a bundled Java runtime and a cutover for every source | Accepted | 2026-12-05 | - |
| [0064](0064-a-serializable-transaction-on-several-shard-groups-warns-or-is-refused.md) | A SERIALIZABLE transaction that works on several shard groups warns, or is refused  | Accepted | 2026-12-05 | - |
| [0065](0065-the-alerts-of-a-server-whose-system-database-is-a-standby-are-kept-in-a-local-file-store.md) | The alerts of a server whose system database is a standby are kept in a local file store | Accepted | 2026-12-05 | - |
| 0066 | Withdrawn: the number was reserved for a decision of the credential-store session and was never used; the decision was written as [ADR 0067](0067-one-credential-store-sealed-per-server-and-bound-to-where-a-secret-may-be-sent.md) instead. No file exists. | Withdrawn | 2026-12-06 | - |
| [0067](0067-one-credential-store-sealed-per-server-and-bound-to-where-a-secret-may-be-sent.md) | One credential store, sealed per server, with each secret bound to where it may be sent | Accepted | 2026-12-05 | - |
| [0068](0068-a-cluster-setting-lists-the-table-owners-that-the-analytics-operations-trust.md) | A cluster setting lists the table owners that the analytics operations trust | Accepted | 2026-12-06 | - |
| [0069](0069-a-default-partition-that-is-empty-at-run-time-is-accepted-by-the-partition-policy.md) | A default partition that is empty at run time is accepted by the partition policy | Accepted | 2026-12-06 | - |
| [0070](0070-an-explicit-adopt-database-operation-registers-a-database-that-sql-made.md) | An explicit adopt-database operation registers a database that SQL made | Accepted | 2026-12-06 | - |
| [0071](0071-kingresd-serves-the-openapi-document-of-its-own-version.md) | kingresd serves the OpenAPI document of its own version | Accepted | 2026-12-06 | - |
| [0072](0072-the-lease-watchdog-is-started-with-the-primary-that-a-restart-brings-back.md) | The lease watchdog is started with the primary that a restart brings back | Accepted | 2026-12-06 | - |
| [0073](0073-stale-lock-files-are-removed-only-when-proved-stale-and-the-image-clears-its-sockets.md) | Stale lock files are removed only when proved stale, and the image clears its sockets | Accepted | 2026-12-06 | - |
| [0074](0074-release-0-4-0-also-carries-phase-8-after-phase-23.md) | Release 0.4.0 also carries phase 8, after phase 23 | Accepted | 2026-12-06 | changes 0058 point 6 |
| [0075](0075-the-operator-upgrades-a-kubernetes-cluster-by-replacing-pods-in-the-order-of-an-image-run-of-kingresd.md) | The operator upgrades a Kubernetes cluster by replacing pods in the order of an image run of kingresd | Accepted | 2026-12-06 | - |
| [0076](0076-the-debian-package-is-also-built-for-debian-12-and-13-each-in-a-container-of-its-release.md) | The Debian package is also built for Debian 12 and 13, each in a container of its release | Accepted | 2026-12-08 | - |
| [0077](0077-a-transfer-that-a-secret-paused-before-its-copy-goes-on-by-submitting-the-prepare-task-again.md) | A transfer that a secret paused before its copy goes on by submitting the prepare task again | Accepted | 2026-12-08 | - |
| [0078](0078-a-server-without-an-instance-of-the-map-group-does-not-read-the-secret-records-from-its-home-instance.md) | A server without an instance of the map group does not read the secret records from its home instance | Accepted | 2026-12-08 | - |
| [0079](0079-the-recheck-of-a-live-transfer-compares-the-primaries-and-the-facts-that-do-not-move-on-their-own.md) | The recheck of a live transfer compares the primaries and the facts that do not move on their own, and says which fact made it stale | Accepted | 2026-12-09 | - |
| [0080](0080-a-server-that-runs-from-an-image-reads-the-release-keys-of-its-image-for-the-key-state-of-the-cluster.md) | A server that runs from an image reads the release keys of its image for the key state of the cluster | Accepted | 2026-12-09 | - |
| [0081](0081-phase-16-is-finished-in-0-5-0-one-build-five-packages-two-images-and-jit-off-by-default.md) | Phase 16 is finished in 0.5.0: one build, five packages, two images, the language entries, and JIT off by default | Accepted | 2026-12-13 | - |
| [0082](0082-the-comparison-campaign-of-0-5-0-runs-on-the-developer-machine-and-every-figure-says-so.md) | The comparison campaign of 0.5.0 runs on the developer machine, and every figure says so | Accepted | 2026-12-13 | changes 0056 (P17-B1) for 0.5.0 |
| [0083](0083-the-key-of-the-image-files-is-recorded-when-every-server-lists-it.md) | The key of the image files is recorded as trusted when every server lists it | Accepted | 2026-12-15 | amends 0080 (issues 88, 89) |
| [0084](0084-ai-agents-work-through-an-mcp-server-of-kingres-cli-with-the-sign-in-of-the-person.md) | AI agents work through an MCP server of kingres-cli, with the sign-in of the person | Proposed | 2026-12-16 | |
| [0085](0085-serializable-across-shard-groups-is-kept-by-group-gates-and-an-epoch-check-in-an-opt-in-mode.md) | SERIALIZABLE across shard groups is kept by group gates and an epoch check, in an opt-in mode | Accepted | 2026-12-22 | issue 99 |
| [0086](0086-the-change-data-capture-runner-runs-as-a-sidecar-container-of-every-server-pod.md) | The change data capture runner runs as a sidecar container of every server pod | Accepted | 2026-12-22 | change data capture on Kubernetes |
| [0087](0087-a-migration-assessment-reads-the-per-table-report-for-a-set-of-proposed-keys-and-the-planned-statements-and-changes-nothing.md) | A migration assessment reads the per-table report for a set of proposed keys and the planned statements, and changes nothing | Proposed | 2026-12-22 | issue 115 |
| [0088](0088-a-configuration-change-has-a-read-only-readiness-result-that-never-certifies-from-a-stale-observation.md) | A configuration change has a read-only readiness result that never certifies from a stale observation | Accepted | 2026-12-22 | issue 117 |
| [0089](0089-a-recovery-drill-report-keeps-service-recovery-restored-redundancy-and-data-verification-apart.md) | A recovery drill report keeps service recovery, restored redundancy and data verification apart | Accepted | 2026-12-22 | issue 118 |
<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<<| [0090](0090-the-comparison-with-postgresql-and-patroni-of-issue-119-is-run-once-on-the-developer-machine-with-a-transfer-workload-that-checks-every-balance.md) | The comparison with PostgreSQL and Patroni of issue 119 is run once on the developer machine, with a transfer workload that checks every balance | Proposed | 2026-12-22 | phase 17; issue 119; builds on 0082 |
>>>>>>>>>>>>>>>>>>>>>>>>>>>>>>>>>>>>>>>>>| [0091](0091-a-primary-runs-only-under-a-lease-of-its-epoch.md) | A primary runs only under a lease of its epoch | Proposed |
========================================="Open decision #" refers to the table "Open decisions" in architecture.md.

## Statuses

- **Proposed**: written, not yet accepted by the project owner.
- **Accepted**: the project owner accepted it. The rest of the project follows it.
- **Superseded by ADR NNNN**: replaced. The text of a superseded ADR is kept.
- **Accepted; the part X is superseded by ADR NNNN**: the decision stands except for the named part.

An accepted ADR is not rewritten. If the decision changes, write a new ADR that says what it supersedes, and change only the status line of the old one. A dated note at the end of an ADR may state what became of a detail (an implemented default, a tool that was replaced) without rewriting the decision.

## How to add an ADR

1. Copy [0000-template.md](0000-template.md) to `NNNN-short-title.md`, where `NNNN` is the next unused number (never reuse a number) and the title is lower case with hyphens.
2. Fill in every section. Cite the section of architecture.md the decision comes from, or say that none does. Keep sourced facts, **[Recommendation]** items and **[Needs verification]** items apart, as architecture.md does.
3. State the costs honestly. State which **[Needs verification]** items the decision depends on.
4. Set the status to Proposed, and add a row to the index above in the same change.
5. When the project owner accepts it, set the status to Accepted and put the date of acceptance in the Date field.
6. Add a work-log entry (see [../dev/documentation.md](../dev/documentation.md)).
