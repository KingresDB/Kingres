# Cluster upgrade from the console (phase 19): the cluster test list

Status: a list, written 2026-12-01 with the real backend of increment C1/C2 (unit tests with fakes pass; **no cluster test has been run**). It belongs to [cluster-upgrade-phase19.md](cluster-upgrade-phase19.md), section 14 (increment T1), and says what each cluster test needs, in the order it should be written, so that the lanes (`p191`, `p192`) are used once, for tests that cannot be answered by a fake. Nothing here runs without the go-ahead of the coordinator and a free lane.

## What the unit tests already settle (and the cluster tests do not repeat)

- The step list, its order, the pause at a step boundary, the committed mark, the wait and the retry rules: `internal/clusterupgrade` over a fake `Cluster`.
- The same step list over the real `upgradebackend.Cluster` with fakes of the helpers, the instances and the operations: `TestAWholeRunOverTheRealBackend`.
- The internal calls (the table, the policy, the size exemption, the frame, the refusals): `internal/internalapi` and `internal/upgradepeer`.
- The preflight rules P1 to P14 as a function of facts: `internal/upgradesvc`; the gathering of the facts from the servers and the helpers: `internal/upgradebackend`.
- The REST operations, their roles and the status codes that the contract documents: `internal/httpapi`.

What a fake cannot answer: whether the real helper, the real package manager, the real instances, the real configuration push and the real system database behave as the code assumes. That is the whole list below.

## Parts that must be connected before the list can run

The build wires the service, the store, the agent, the Cluster and the Fetcher. These parts of `cmd/kingresd/upgrade.go` answer `ErrNotWired` or `Unread` (the preflight is blocked by check P0 with their names) and are the first work of the next increment; every test below that starts a run needs them:

| Part | Where it ends today | What it must do |
|---|---|---|
| The groups, their standbys, the failover and lease state | `upgradeObserver.Cluster` (`Unread`) | `GroupFacts` (synchronous, standby in sync, expected pause), `FailoverRunning`, `LeaseLost` |
| `check_cluster()` of every distributed database, the critical alerts, the extensions of each database, the atomic visibility modes, the service state of the other servers | `upgradeObserver.Cluster` (`Unread`) | `CheckClusterBad`, `CriticalAlerts`, `Extensions`, `Visibility`, `Servers[id]` |
| The health of a server in the wait step | `upgradeObserver.Health` | instances running, standbys streaming and back in `synchronous_standby_names`, leases held, version is the target |
| The final check | `upgradeObserver.FinalCheck` | versions, `check_cluster()`, extension packages, instances, standbys |
| The routing settings through the configuration push | `upgradeOperator.ReadSettings`, `WriteSettings` | the five settings of `kingres_shard` (the manifest's list), cluster level, tagged "set by the upgrade", wait until every server holds them |
| The atomic visibility modes | `upgradeOperator.SwitchVisibilityOff`, `RestoreVisibility` | phase 8's own operation and its readiness check |
| The displaced primaries | `upgradeOperator.PrimariesDisplaced`, `RestorePrimaries` | `replication.restorePreferredPrimaries` and the alert when the load does not allow it |
| The restore of the preferred primaries from the Upgrade page | `Service.Restore` (nil: the operation answers `unsupported_operation`) | the same task |
| The store of the receiving servers | no janitor on a server that is not the leader | keep the files while `mixed`, remove them after |

## The fixtures

1. **Two clusters of two servers each, one per PostgreSQL major** (lanes `p191` on 18, `p192` on 19), built from this branch as the old release, and a **synthetic release N+1** built from the same tree with a higher version number, signed with a test key whose public key the clusters trust (the synthetic release of section 14). The release carries: an extension version bump (`kingres_shard` 0.10 to 0.11 in a test-only script), a migration of the system database (one additive migration), the routing settings list, `preload_changes: false`, an unchanged `internal_version`.
2. A **fake GitHub** (HTTPS, a release API, assets) that the control plane reaches by the test-only address setting, for the fetch path; the upload path needs none.
3. A **write load** (a distributed table with a counter per bucket written by a client that records each acknowledged write) and a reader that checks, at the end, that no acknowledged write is lost and no row is doubled.
4. The helper from the **real package** (`kingres-upgrade-helper`, its units) on each server, in the containers of the packaging tests (`packaging/test`), not a fake. The lanes of `clustertest` run kingresd directly from a tree and have no helper: the first test of the list decides how the two meet (see "Open", below).

## The tests, in order

Each says what it proves and what it needs beyond the fixtures.

| # | Test | Proves | Needs |
|---|---|---|---|
| 1 | **The happy run, both majors.** Preflight with every check ok, `startUpgrade`, the run to `done` under the write load; the state goes `none`, `mixed`, `none`; the versions on every server; the routing settings and the visibility modes are back; the store of the leader is empty and the others' are cleaned; no acknowledged write is lost | the whole path, the order of the steps in time, the real helper under the real unit | all parts above, the synthetic release |
| 2 | **The preflight against a real cluster**: each check blocked in turn by a real condition (a stopped server, a server without a helper, a missing file, an older platform, a failover under way, a group without a synchronous standby not accepted, a key operation, an unfinished task, `check_cluster()` with a damaged database, a critical alert) and the answer of the start | the facts are read from the real thing and every refusal is the one the design says | the fact parts |
| 3 | **The fetch path**: `fetchUpgradeRelease` from the fake GitHub and from an upload; every server verifies; a file that is damaged on one server (changed in its store) is `E_HASH` and nothing is installed | the receive call over the real mutual TLS with a 1 GiB-class file, the idle deadline, the quota, the repeat | the fake GitHub |
| 4 | **The leader's own install**: the install step of the leader's server ends the very `kingresd` that runs the task. The task is picked up by the next leader (or the same server when it returns), asks `status` with the request key, and goes on. Both outcomes: the leader returns as leader, and another server takes over | the replay of a request key, the order (leader last), the engine's resume | the real helper |
| 5 | **A failover of group 0 at each point of the leader's own install** (before the unpack, during, after, after the restart), both outcomes; the migration step then runs on the new group 0 primary | finding H1: the schema is migrated by the step and not by the start | the failover hook of the tests |
| 6 | **A fault at every step**, in the way the task engine tests do (a kill of kingresd at the step, the leader changed at the step, a lease lost): the run resumes at the step and the result is the same as the happy run | the idempotence of each step against the real system | the fault hooks of `clustertest` |
| 7 | **The pause and the resume**: `pauseUpgrade` at a step boundary, between two servers, under load; `resumeUpgrade`; a pause that is requested twice; a pause after the point of no return; the pause that the run raises itself (a busy helper, a server stopped on purpose, a server that does not return in time) | the flag, the boundary, the messages | |
| 8 | **The cancel**: before the first install (the state stays `none`), after it (the state stays `mixed`, the task is `canceled`, a new run to the same target finishes), after the point of no return (the task is paused and says so); `restoreUpgradePrimaries` in the stop state | the meaning of cancel in each phase; the exclusion by state | |
| 9 | **The exclusion by state**: while `mixed`, each refused kind (rebalance, a table operation, an export, `server.add` of an old server, `preload.update`, `config.restart`, `extension.install`) is refused with `cluster_upgrade_in_progress`; the allowed ones (`server.failover`, `server.remove` of a dead server, a backup) are not; the forced `declareUpgradeConsistent` for a server that never returns | KX010 and KX011 against real tasks | |
| 10 | **A package that fails verification on one server** (E_HASH), **a helper that refuses one** (E_BUSY from a second request, E_DEPENDENCIES from a dependency that the test removes, E_SPACE with a full volume): the run stops before anything is installed, or pauses with the instruction, and nothing is changed | the translation of the refusals and the places they can occur | the real helper, a full volume |
| 11 | **Disk full in the middle of an install** | `E_INSTALL`/`E_HALF_INSTALLED`, the state `mixed`, the guide's recovery | the real package manager |
| 12 | **A server that dies during its own install and does not return**; the forced `declareUpgradeConsistent` after the server is removed | the way out | |
| 13 | **A key retired in the middle of a run** (the helper reads the keys again): the next install is refused with `E_NOTE_SIGNATURE`, the task pauses; the replay of an install that is done is still answered | the keys under the lock | the key set fixtures |
| 14 | **An extension update that fails on one node** (a database that cannot be opened, an extension with no update path): the run stops at the step and says which; the point of no return is already passed; the resume finishes | the committed step | |
| 15 | **A failover during the run and the restore at the end**: a group fails over while a later server restarts; step 11 offers and does the restore, or raises the alert when the load does not allow it | the primaries step | |
| 16 | **The routing settings**: while the run is in progress, bulk `INSERT`, `INSERT ... SELECT`, a row with a non-constant key and `COPY` into distributed tables are refused; a superuser's change of one of the settings in the middle is overwritten at the end and the console says so; the record survives a cancel and a second run, and is cleared only by the restore | the record is outside the task | |
| 17 | **Atomic visibility**: a database in a mode above `off` is a warning that needs `acceptVisibilityGap`; the run records the modes, lowers them, restores them; a mode that cannot be restored leaves the record and the alert and does not fail the run | the phase 8 agreement | phase 8 on the lanes |
| 18 | **A release that changes what a release must not**: an `internalapi.Version` bump, a preload change, a removed `kingresd.json` key, a new library dependency, a sysdb version that the installed code cannot read: each is a refused start with the reason (P4, P10, P14, P3, P4) | the checks against a real manifest | the synthetic variants |
| 19 | **A mixed pair of versions**: the previous release's binary serving the internal calls against the new one over every entry of `Calls` (the golden files of the compatibility test), and the Upgrade page's reads while the cluster is mixed | the internal API across one step | the previous release's package |
| 20 | **The key set through the console path**: a rotation through a transition release; an added and endorsed key; an added key without an endorsement that stays pending; a retired key; a release signed by an unknown key; a forged, expired or replayed endorsement | `addUpgradeKey`, `retireUpgradeKey`, `listUpgradeKeys` against the real helpers | |
| 21 | **A planned switchover between two versions and a hard failover** (the matrix of the design, section 11) | the limits that the design states | the measurement rig of M0 |
| 22 | **The pause of writes and the stall**, both durability levels, the grace expiring (section 10) | the numbers that P9 shows | M0 |
| 23 | **One recorded manual run against a real GitHub release** | the whole chain with the real service | V1, by the owner |

## Open (decide before the first run)

1. **Where the real helper lives in the tests.** The lanes start `kingresd` from a tree, as one user, with no package and no systemd. The helper needs root, a socket unit and the package manager. Two ways: run the tests in the containers of `packaging/test` (a real package install, two servers per cluster, Docker and disk), or give the lanes a **test helper** that implements the wire of the helper over a directory and a counter (the wire is `kingres/verifier/internal/upgrade`) and have the container tests prove the real helper once (H1). The first way tests the real thing and costs Docker capacity; the second runs on the lanes and does not test the package manager. This list assumes the first for tests 1, 4, 10, 11, 13 and 20, and the second for the rest.
2. **The synthetic release's key.** The clusters under test must trust a test key; the code that adds a trusted key at start is a test hook that must never be in a release build (the pattern of `testregistry.go`).
3. **The size of each cluster.** Two servers is the least that shows the order (the leader last) and a standby; three show a group whose primary is neither the first nor the last. Start with two and add the third for tests 5 and 15.
