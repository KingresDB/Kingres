<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# The upgrade of a KingresDB cluster on Kubernetes: the image run and the operator's part

Status: accepted; the owner answered Q1 to Q8 on 2026-12-06 (section 12) and chose to build `update.imageCheck: Pod` in 0.4.0 (section 14). Proposed 2026-12-05. Written before the code ([ADR 0016](../adr/0016-go-backend-react-frontend-openapi-first.md)); the code of this increment follows it. ADR: [NNNN-the-operator-upgrades-a-kubernetes-cluster-by-replacing-pods-in-the-order-of-an-image-run-of-kingresd.md](../adr/NNNN-the-operator-upgrades-a-kubernetes-cluster-by-replacing-pods-in-the-order-of-an-image-run-of-kingresd.md) (the number is a placeholder; the coordinator numbers it at the merge). The owner's questions and answers are in section 12.

Builds on: [kubernetes-phase21.md](kubernetes-phase21.md) (section 15 and the requirements A1 to A4 of 15.1, the decision R-P21-4 and the fallback of 15.3), [cluster-upgrade-phase19.md](cluster-upgrade-phase19.md) (the run, P1 to P14, pause and resume, the frozen step list, section 9 and 12), [releases-0.3-0.4-integration.md](releases-0.3-0.4-integration.md), the guides [kubernetes.md](../guide/kubernetes.md) and [upgrade.md](../guide/upgrade.md), the code of `kingres/operator`, `kingres/control-plane/internal/clusterupgrade`, `upgradesvc`, `upgradebackend` and `upgradepeer`.

## 1. The design in twelve lines

1. In 0.3.0 an upgrade on Kubernetes is manual (R-P21-4): the operator reports `UpgradeUnsupported`. This design replaces that for a cluster whose servers all run from the image and are driven by the operator.
2. `kingresd` stays the authority. The order of the servers (the manager leader's server last, the others by id), the preflight P1 to P14, the pause and the resume, the migration of the system database, the update of the extensions, the final check and the exclusion by the state `mixed` are those of phase 19 and are **not written again**: the image run is a second task kind, `cluster.upgrade.image`, whose steps are built by the same code (`clusterupgrade.run`) as the package run's. It differs in two places only: there is no `Receive and verify` and `Install on <server>` is `Await image on <server>`.
3. The operator is the hands. When a person changes `spec.version` (and `spec.image.digest`), approves the staged revision with the confirmations in `spec.update.approve`, and the preflight of `kingresd` passes, the operator starts the run with `driver: operator`, lets the StatefulSet template take the new image, and then deletes **only the pod that the run says it is waiting for**, when every guard of section 6.3 holds, and waits for it to come back. It never chooses an order, never decides a wait, never pauses, resumes or cancels the run, and never answers a confirmation.
4. A server that runs from the image cannot be upgraded from the console: the console and `kingres-cli` refuse to start an image run ("change the resource; the operator starts it"). The console shows the run, the server it awaits and what the operator does.
5. The package run, its step list (`testdata/steps.golden`), its REST operations and its helper are **unchanged**.
6. **The first upgrade into a version that has this is manual.** The run is a task kind of the *running* `kingresd`. A cluster that runs 0.3.0 has no image kind, so the step from 0.3.0 to the first release that carries this design is the manual procedure of [kubernetes.md](../guide/kubernetes.md); the first operator upgrade is from that release to the next (section 3).
7. The refusals are `kingresd`'s (downgrade, a skipped minor, a changed internal API, mixed packages, a server stopped on purpose, a missing backup confirmation) and the operator's own cheap ones (no downgrade, same PostgreSQL major, no digest) before it asks.
8. The trust anchor of the image is the digest the person approved; the trust anchor of the *release* (its manifest) is the signed sums, checked by `kingresd` exactly as for packages.
9. The REST contract grows additively (section 5); the revision is `0.48.0`. The run's state lives in the task row and in the existing `cluster_upgrade_state`; one migration (placeholder number `0990`) extends the exclusions `KX011` and `KX012` of migrations 0048 and 0049 to the new kind, which they name by kind.
10. Every restart of the operator, of the leader, of the pod that is deleted, and every stale read is safe, because the guard of the delete is re-read just before it and a delete is made at most once per attempt (section 6.3).
11. What is tested here: the step list, the await step, the preflight variant, the start refusals, the awaiting marker, and the operator's whole state machine with fakes and the fake Kubernetes client. What is **owed** and needs a heavy slot: the kind cluster test (T7 and T35 of the Kubernetes design) on both majors, with a kill of the operator after each deletion (section 11).
12. Judgement of the release line (section 13, decided by the owner on 2026-12-06): **0.4.0**, not 0.3.1, because it adds a task kind and additive REST fields (the 0.2.x patch releases kept the contract), and its end-to-end proof needs kind runs on both majors.

## 2. What exists and what is missing (read from the tree of 0.3.0)

| Part | Today | Missing for this design |
|---|---|---|
| `clusterupgrade` | one kind `cluster.upgrade`; the list `Preflight`, `Receive and verify on S`, `Take a restore point`, `Switch the routing settings off`, `Install on S`, `Wait for S` per server, `Migrate`, `Update the extensions`, `Switch the routing settings back`, `Restore the atomic visibility modes`, `Restore the preferred primaries`, `Final check`, `Clean the store`; the list is a compatibility contract (golden file) | the second kind and its golden; the await step; the marker |
| `upgradesvc`, `Evaluate` | P3 blocks a server that `FromImage`; P2 and P8 need the helper and the store | the variant of the checks |
| `upgradepeer` agent | reports `fromImage` (from `/.dockerenv`, `/run/.containerenv` or the orchestrator `kubernetes`: a pod of containerd has no marker file) and the platform | `orchestrator` (the setting of the server) |
| REST | 20 operations of the tag Upgrade; `startUpgrade` takes `version`, `confirm`, `confirmBackup`, `acceptOutageGroups`, `acceptVisibilityGap` | `driver`, `approvedBy`, `imageDigest`; `UpgradeStatus.imageRun`, `variant`, `awaiting`; `UpgradeServerState.fromImage`, `orchestrator` |
| Operator | `stageUpdate` stages a change of `spec.version` and sets `UpgradeUnsupported`; `upgrade.Driver`, `MissingConfirmations` and `MayDeletePod` exist; the template is held at the old version while the update is staged (`VersionAnnotation`); `updateRunning` holds the scale and the budget | a real driver (REST), the approval, the preflight, the start, the release of the template, the delete loop, the end, the conditions; the closed table of operations needs the upgrade reads and `startUpgrade` |
| Console, `kingres-cli` | the Upgrade page and `kingres-cli upgrade` start package runs | the refusal of an image run, the display of `variant` and `awaiting`, the status line |

## 3. Which versions can use it

The run is a task kind that the **running** `kingresd` must know. The leader that runs the run is the old version. Therefore:

- `GET /upgrade` answers `imageRun: true` when this `kingresd` has the kind. A server of 0.3.0 answers nothing for the field (absent reads as false). The operator reads it from the leader; absent or false gives `UpgradeUnsupported` with the reason "the running version of KingresDB has no image run: use the manual procedure for this step".
- The step into the first version that has the kind is manual; every later step is by the operator. If this ships in 0.4.0, the first operator upgrade is 0.4.0 to 0.4.1 (or 0.5.0).
- The release that is the *target* must carry a signed manifest (the same file as for packages: `kingres-upgrade-<version>.json`, format 1, in the signed sums), because `P4`, `P7`, `P10` and `P14` read it. A target without it is refused (P3: "the release has no manifest").
- The preflight rule P4 `internal_version` equal to the installed one holds: a release that changes the internal API of the servers is not rolled pod by pod, for images either, and the operator says "use the manual procedure with all pods stopped" (the guide).

## 4. The image run in the control plane

### 4.1 The kind and the step list

New constant `clusterupgrade.KindImage = "cluster.upgrade.image"`, same subject (`cluster`/`upgrade`), so that one run of either kind exists at a time (`task_one_active_per_subject`). Its steps, built by the same `run` struct:

```
Preflight
Take a restore point
Switch the routing settings off
Await image on server <s1>
Wait for server <s1>
...
Await image on server <sN>
Wait for server <sN>
Migrate the system database
Update the extensions
Switch the routing settings back
Restore the atomic visibility modes
Restore the preferred primaries
Final check
Clean the store
```

The names and the order are frozen like the package run's: a second golden file `testdata/steps-image.golden`, and the test `TestImageStepListIsFrozen`. The shared steps are the same functions; `Clean the store` removes the manifest files of the release (there are no packages in the store of an image run). A change of this list is a new kind (`cluster.upgrade.image.v2`).

`Input` gets one optional field, `variant` (`"image"`; absent is the package run), so that the same JSON reader serves both. For the image variant `Validate` does not ask for `platform` or `files`. `OrderServers` is used unchanged (leader's server last, the others by id).

### 4.2 The step `Await image on <server>`

It is `install` without the helper. Per call:

1. If the server already reports the target version (`Health.VersionIsTarget`): done (this is also how a run that was started again skips servers that are done, P4 idempotence by target version, and how a resumed run skips what is finished).
2. The same pre-step checks as the package run's install: a cancel that arrived is taken; `leaderOrder` (a failover that moved the manager leader onto a server that is not last pauses the run once, with the marker, exactly as in the package run); a server that is stopped on purpose or does not answer pauses the run before anything is awaited (P1 of the phase 19 design, kept: a new pod would lose a stopped state, so the run refuses first and names the server).
3. `MarkMixed(target)` (idempotent). From here the cluster is `mixed`, the routing settings are off and the restore point exists (the steps before it ran).
4. **Publish the wait.** The step ends with `task.Later(poll, reason)` where the reason carries the marker `[awaiting <server id> since <RFC3339 time>]` just before the wait stamp the run already keeps (`[wait await-image/<id> began <time>]`; the two times are the same). `since` is the identity of the attempt: a pause or a resume replaces the detail, so a resumed run publishes a new `since` and an old reading can never match it.
5. Each later call reads the server again; when it reports the target, done. After `Timing.AwaitTimeout` (new, default **30 minutes**: pulling an image and a restart of a pod take longer than a package install; decided by the owner on 2026-12-06, Q5) the run **pauses** with the reason "server S did not run the new image within 30m0s (...)", the next server is not touched. The operator never resumes it (section 6.5).

The marker is read by `clusterupgrade.ParseAwaiting(detail)`; `GET /upgrade` and `getTask` give it as the field `awaiting` (section 7). It is published **only** by this step, only while the step waits, so it is empty while the run is paused, cancelled, failed or done (the detail is replaced on every pause, and the task state is not running), and it appears only after steps 1 to 3 of the run (the state is `mixed` and the routing settings are off). This is A3 of the Kubernetes design ("a guard, not a hint").

`ExpectedRevision` of the earlier operator interface is dropped: the run cannot know the revision of a StatefulSet that the operator creates after the run started, so the operator keeps its own record of the revision it released (section 6.2) and the run's part of the guard is the server and `since`.

### 4.3 Wait, migration, extensions, the end

`Wait for <server>` is unchanged: every instance running, every standby in sync and back in the synchronous set, the standby of the server's own group streaming and in sync, the leases held, and the server's own `kingresd` at the target version. The rest of the run (migrate, point of no return, extensions, routing back, visibility, primaries, final check, clear `mixed`) is the same code. A run that failed before the first await ends with the state `none`; after it the state stays `mixed` until a run of the same target ends it or an administrator declares it consistent (phase 19, section 12).

The build commit check that A3 asked for is **not built yet** (Q3, decided by the owner on 2026-12-06): it needs a field that the signed manifest of today does not carry (`upgradestore.Manifest`), and `Health` reads the version only. The owner's reading: `build_commit` goes into the signed manifest in the release **after** the one that ships this, and `Wait` checks it then. What is built now is only what keeps that possible: the strict parser of the control plane (`upgradestore.ParseManifest`) and the strict parser of the verifier accept an optional `build_commit` key (a lowercase hex commit id of 7 to 64 characters), ignore it when absent, and nothing reads it yet; there is no `Wait` check. A release that carries the key and a `kingresd` that does not know it would otherwise be refused as an unknown key, which is why the parsers come first.

### 4.4 The preflight for the image variant

`Facts` gets `Variant` and `Driver`. `Evaluate` changes three checks and nothing else:

- **P2 (helper and key)** is "not applicable: no server has a helper" for the image variant; the signed sums are still required (`SignedByTrusted`). The keys that the signature is checked against come from the files of the image: a server without a helper reads `/opt/kingres/share/release-keys` itself and reports it as its key set, and `reconcileKeys` makes a key trusted when every server lists it, as for helpers ([ADR 0080](../adr/0080-a-server-that-runs-from-an-image-reads-the-release-keys-of-its-image-for-the-key-state-of-the-cluster.md)). Without that, the project key could never become trusted on an image cluster. Only the official image does this: the build marker `/opt/kingres/share/IMAGE-BUILD` is there and the helper binary is not; a package server in a container keeps its helper as the authority. A trusted key is not taken back because a server did not answer.
- **P3 (files)** becomes: every server `FromImage` **and** `orchestrator` is `kubernetes`; none runs from packages (a mix is refused and the server is named); the start says `driver: operator` (a console or CLI start of an image cluster is blocked with "this cluster runs from the image: change the resource, the operator starts the run"); the release has its manifest and verified sums in the store of the leader. A cluster of packages started with `driver: operator` is blocked too ("no operator drives this cluster"). A compose cluster or a chart-only cluster (no operator, `orchestrator: none` or `driver` console) keeps the old refusal, with the pointer to the manual procedure.
- **P8 (disk space)** checks the data volume only (no files are copied).

P1, P4, P5, P6, P7, P9 to P14 are read as they are, from the manifest and the cluster. `kingres-cli upgrade preflight` and the console preflight show the same list for an image cluster; `startable` is false for a console start, which is the refusal.

### 4.5 The release must be in the store of the leader

The manifest, the sums and the note of the target are fetched (`fetchUpgradeRelease`, which needs `fetchEnabled`) or uploaded (`createUpgradeUpload`), as for packages. For an image cluster the fetch gets only these three small files (no package set: the servers have no platform). The operator **does not change `fetchEnabled`** (it is the administrator's consent to contact GitHub). It calls `fetchUpgradeRelease` only if the setting is already on, and otherwise says in the condition `UpdatePending` "the release X is not in the store: fetch it in the console, or upload its manifest" (**[Owner]** Q2).

### 4.6 Start, audit, pause, resume, cancel

`startUpgrade` with `driver: "operator"` on an image cluster starts `cluster.upgrade.image`. The body also carries `approvedBy` (free text, at most 256 characters: the Kubernetes user from the managed fields of the resource) and `imageDigest` (`sha256:` and 64 hex characters), both only with `driver: operator`; both go into the audit event `upgrade.start`. `pauseUpgrade`, `resumeUpgrade` and `cancelUpgrade` accept a run of either kind; `cancelUpgrade` keeps its typed confirmation and its semantics (before the first await the state stays `none`; after it the state stays `mixed`; after the point of no return it is an abandon). `declareUpgradeConsistent` and the exclusion by the state are unchanged. The operator never calls pause, resume or cancel: they are not in its closed table.

## 5. REST contract changes (revision 0.48.0, additive only)

All members are optional and appended; nothing is required that was not.

| Where | Addition |
|---|---|
| `StartUpgradeRequest` | `driver` (`console` default, `operator`), `approvedBy` (string, 1 to 256), `imageDigest` (`^sha256:[0-9a-f]{64}$`); `approvedBy` and `imageDigest` are 422 without `driver: operator`, and `driver: operator` without both is 422 |
| `UpgradeStatus` | `imageRun` (boolean, this `kingresd` has the image kind), `variant` (`packages`, `image`, absent when no run), `awaiting` (`{serverId, since}`, absent unless the run waits for a server's image, as in 4.2) |
| `UpgradeServerState` | `fromImage` (boolean), `orchestrator` (`none`, `kubernetes`) |
| Problem codes, operations, roles | none new: the refusals use `upgrade_blocked` (409) and `validation_failed` (422) |
| Audit | `upgrade.start` details carry `driver`, `approvedBy`, `imageDigest` |

The operator's closed table (K1) gains `getUpgradeStatus`, `getUpgradePreflight`, `listUpgradeReleases`, `getUpgradeSettings`, `fetchUpgradeRelease` and `startUpgrade`, and nothing else of the tag. The forbidden list gains `pauseUpgrade`, `resumeUpgrade`, `cancelUpgrade`, `declareUpgradeConsistent`, `restoreUpgradePrimaries`, `addUpgradeKey`, `retireUpgradeKey`, `updateUpgradeSettings` and `checkUpgrade` (a call to GitHub is the administrator's consent, not the operator's). `startUpgrade` needs `kingres_admin`, which the operator's account has. The Role of the operator chart gains the one verb `delete` on `pods` (a Role cannot name a pod by a pattern, so it is the pods of the namespace, as the verbs on StatefulSets already are); the render test and the goldens say so.

`kingres-cli`: `upgrade status` prints the variant and the awaited server; `upgrade start` on an image cluster prints the refusal and the pointer to the resource; `upgrade preflight` works for both. The console: the Upgrade page shows "Managed by the Kubernetes operator" with the awaited server and `since`, hides the start form for an image cluster, and the servers table shows `fromImage`.

## 6. The operator

### 6.1 The state machine

`status.update.phase` today is `Staged` or empty. It becomes the closed list below; `updateRunning(kc)` is true for every phase after `Staged` (the scale, the memory change, the certificate rotation and a re-add are held while it is true, and the disruption budget stays at 0).

| Phase | Meaning | Leaves when |
|---|---|---|
| (empty) | nothing staged | `spec.version` differs from the running version |
| `Staged` | recorded, nothing restarts; the template keeps the old version (K8) | the approval names this revision and every confirmation and the digest are there |
| `Starting` | the preflight of `kingresd` passed and `startUpgrade` was sent (the run id is in `status.update.runId`) | the run reports its first await |
| `Rolling` | the template was released to the new image; the loop of 6.3 runs | the run is `done` |
| `Paused` | the run is paused, failed or cancelled; the operator waits for a person | the run runs again (a resume), or ends |
| `Done` (then cleared) | the run is done: the new version is recorded, the budget restored, the held scale resumed | the next pass clears it |

The status also holds `target`, `revision`, `runId`, `awaitingServer`, `releasedRevision` (the revision hash the operator released; 6.2) and `imageDigest` (the digest that was approved: while the update runs the template is made from `target` and this digest, whatever the resource says meanwhile; the number of the revision is kept when the update ends, so that an approval of an old revision never matches a new one) and, for a refusal, a condition `UpdateBlocked` whose message is the list of the reasons.

### 6.2 One pass, in order

1. **Stage** (unchanged): a change of `spec.version` is recorded as revision N+1, `UpdatePending`. A target lower than the running version is `Blocked` with `UnsupportedVersion` (no downgrade, K10). A target with another PostgreSQL major is impossible (the CRD marks it immutable; the image tag carries it). Nothing restarts.
2. **Capability.** The operator reads `getUpgradeStatus` from the leader. `imageRun` false or absent, or a server that is not `fromImage` and `orchestrator: kubernetes`: condition `UpgradeUnsupported` (reason `NoImageRun` or `NotAllImage`), message naming the manual procedure. No call of any other kind is made.
3. **The release.** `listUpgradeReleases` shows the target `stored` and `verified`; else 4.5.
4. **Approve.** The operator waits until `spec.update.approve.revision` equals the staged revision; it builds the request from the resource (`MissingConfirmations` lists what is missing; it never supplies one, T35): the typed version equals the target, `backupConfirmed`, the outages for every group the preflight lists without a synchronous standby, the visibility gap when the preflight lists a database, the digest equal to `spec.image.digest` (a tag alone is refused), and `approvedBy`. **Correction of requirement A4 (2026-12-05):** the managed fields of a Kubernetes object name the *field manager* (kubectl-edit, helm, a GitOps controller) and the time of a write, not the user; the user is only in the audit log of the API server. So `approvedBy` is the name of the field manager that last wrote `spec.update.approve` and the time (never the operator's own writes), kept in `kingresd`'s audit event, and the guide says that the Kubernetes audit log is the record of the user. When no other manager wrote it, the operator does not start. The outage of a group and the visibility gap are not checked by the operator's own rule: they are facts of the preflight (a group without a synchronous standby, a database in an atomic visibility mode), so the operator reads the preflight and names what the approval lacks; `kingresd` refuses a start that lacks one.
5. **Preflight.** `getUpgradePreflight` for the target; any `blocked` check is copied to the condition `UpdateBlocked` (the ids and the reasons) and the operator waits and asks again every pass. On the Kubernetes side it requires every pod `Ready` and the budget at 0 (it sets the budget first).
   **Image check (`update.imageCheck: Pod`, section 14).** When the preflight passes and every pod is Ready, and before the start, the operator makes the check pods and waits for them; a failing node means no start.
6. **Start.** `startUpgrade` with `driver: operator`. The answer's task id is written to `status.update.runId` **before anything else is done** and the phase becomes `Starting`; the same pass writes nothing to the StatefulSet. A 409 `upgrade_in_progress` for a run that this status does not know is adopted (the run of another attempt with the same target is read and followed; another target is `UpdateBlocked`).
7. **Release the template.** Only when `getUpgradeStatus.awaiting` is first non-empty (the run has set `mixed` and switched the routing settings off), the operator lets the StatefulSet take the new image: the held version (`VersionAnnotation`) is released, the template gets `spec.version` and `spec.image.digest`, and the operator records the new `updateRevision` of the StatefulSet in `status.update.releasedRevision` after reading it back. A pod that Kubernetes recreates before this point starts on the old image; one recreated after it starts on the new image, and the run's `Wait` and its recomputed leader check handle it (phase 19, section 9).
8. **The loop** (6.3) while the run is `running`.
9. **The end.** The run is `done` and `getUpgradeStatus.state` is `none`: the operator clears `UpdatePending`, records the version (the observation does), restores the budget, clears the update status, and the held scale-up or re-add proceeds on the next pass.

A pass that fails halfway repeats safely: each step reads its own result first (the run id, the released revision, the pod UID) and does nothing twice.

### 6.3 The delete of a pod, and why it cannot happen twice

The operator deletes pod `P` (never forced; a normal delete with the pod's own grace period) only if **all** hold, checked against fresh reads (the uncached reader) just before the delete:

- (a) the run is `running` (not paused, cancelled, failed or done) and `awaiting` is non-empty and names a server whose pod is `P` (the server id is `<pod>.<headless>.<namespace>.svc`);
- (b) `awaiting.since` is the one the operator saw in the first read of this decision (the run was read twice, with the delete between none of the two);
- (c) `P`'s UID is the one the operator read and `P` has no deletion timestamp;
- (d) `P`'s `controller-revision-hash` is **not** `status.update.releasedRevision` (it has not been replaced yet) and the StatefulSet's `updateRevision` is equal to `releasedRevision` (nothing else changed the template);
- (e) every other pod is `Ready` (the run's `Wait` guarantees the data side; this is the Kubernetes side, so that a pod that is down for another reason is not made worse);
- (f) the leader's server is last: this is the run's order, not the operator's, so nothing is checked here.

The state after the delete is kept in no memory: the new pod has another UID and `releasedRevision`, so (c) and (d) reject a second delete; a restart of the operator at any point reads the same objects. The test kills the operator after each of the steps (section 11, the kind test; in the unit test the pass is repeated with each fake read made stale).

### 6.4 What the operator holds while the update runs

The existing hold: no scale, no memory change, no certificate rotation, no re-add (`server.add` is refused while the state is `mixed`), the disruption budget at 0. A change of `spec.version` while a run goes on is `Blocked` ("an update to X is running"), except back to the same target. A change of `spec.image.digest` during the run is refused.

### 6.5 Failures, pauses and cancel

| Event | `kingresd` | Operator |
|---|---|---|
| The image cannot be pulled (`ImagePullBackOff`) | the await step times out and pauses the run (30 minutes) | `UpdateBlocked`, reason `ImagePullFailing`, the container's message from the pod status, with the manual image check of the guide; waits; never resumes. After the person fixes the pull and resumes in the console the loop goes on |
| The new pod crashes | `Wait` times out, pauses | `UpdateBlocked`, reason `PodNotReady`, the pod's last log lines are **not** copied (K6) |
| A server's pod is deleted by someone else | its `Wait` or `Await` fails or waits; the run decides | nothing special: the guard (d) holds |
| The leader's pod is deleted by the operator | a new leader takes the run (phase 19 section 9) | the next pass reads the run from the new leader |
| A cancel in the console | per phase 19 | `Paused`, message "the run was cancelled: the cluster is `mixed`; the pods are as they are"; no automatic rollback and no automatic restart of anything |
| The resource is deleted | the run goes on | the finalizer path of the existing cleanup; nothing of the run is cancelled |

There is **no rollback**: the guide's recovery procedure (restore from the backup the person confirmed) stays the way back.

### 6.6 Refusals, in one place

| Refusal | Where | What the user sees |
|---|---|---|
| Downgrade | the operator before anything (`UnsupportedVersion`); `kingresd` P4 again | the resource is `Blocked` with the two versions |
| Skipping a minor / below `min_from` | `kingresd` P4 from the signed manifest | `UpdateBlocked` with P4's reason, which names the lowest running version and `min_from`. The operator has no copy of the supported steps |
| Mixed PostgreSQL majors | impossible by the CRD (`postgresMajor` immutable, the tag carries it); the target release must carry the cluster's major (`kingresd`) | `UpdateBlocked` |
| Mixed packages and images | `kingresd` P3 names the server | `UpgradeUnsupported`, `NotAllImage` |
| The running version has no image run | `imageRun` absent | `UpgradeUnsupported`, `NoImageRun` |
| A missing confirmation, or no digest, or a tag alone | the operator (`MissingConfirmations`) | `UpdatePending` lists what is missing; nothing starts |
| A backup, the outage of a group, the visibility gap, a server stopped on purpose, a failover, a lost lease, `check_cluster()` | `kingresd` (the preflight) | `UpdateBlocked` with the check ids and reasons |
| A release that changes the internal API, the preload list or a `kingresd.json` key | `kingresd` P4, P10, P14 | `UpdateBlocked`: "use the manual procedure" |
| A console or CLI start of an image run | `kingresd` P3 | the message that names the resource |

### 6.7 What the console and the status show

The resource: `status.update` (`target`, `revision`, `phase`, `runId`, `awaitingServer`), the conditions `UpdatePending`, `UpdateBlocked` and `UpgradeUnsupported`, events for the start and for each pod deleted (the server and the run id; no secret), and the print column `Phase` (`Updating` while a run is on). The console (any server): the Upgrade page with the banner, the run's steps, the awaited server and `since`; a person who is an administrator can pause, resume and cancel from there (the operator never does).

## 7. Tests

**Added on 2026-12-06 (with the owner's answers).** The image check: the pod that is made (node, image with the digest, command, no volume, owner), a pass that starts the run and removes the pods, a node that fails (pull failure, another digest, exit code, timeout) and means no start, the repetition after two minutes, the validity of a pass, `Forbidden` on create, pods that are not scheduled, and `Manual` making no pod (a mutant that ignores the pull failure fails the test); the chart: no `create` on pods and no policy by default, the verb and the policy with `imageCheck.enabled`. The names of the client Service in the PostgreSQL certificate: the setting, the names the CA signs, a request for a name that the signer does not vouch for is refused, the environment of the operator's StatefulSet and of the chart (the golden files). The optional `build_commit` in both parsers (the shared fixture). The registry digest script (`test-registry-digests.sh`).

Control plane (host, PostgreSQL only where a test already needs it): the step list and its golden (both kinds, one test each); `awaitImage` with the fake `Cluster` (done at once; waits and publishes; times out and pauses; a server stopped on purpose; a leader that moved; a resume gives a new `since`; a cancel before the await); the marker round trip; `Evaluate` for the variant (an image cluster with the operator driver passes P3; a console start is blocked; a mix is refused with the server named; P2 and P8); `Start` (the kind, the 422 combinations, the audit details); the status fields; the golden of the package list is unchanged (a mutant that edits it fails). Contract: `check-contract`, the generated `schema.d.ts`, the closed-table test of the operator against the contract. Operator: the guard of 6.3 as a table test of every condition, the whole state machine with the fake driver and the fake Kubernetes client (each phase transition, each refusal of 6.6, the passes repeated and the reads made stale, a restart between every two steps), the closed table, the CRD. Windows: all of the above run on Windows (PostgreSQL tests skip).

## 8. What is not built and why

- The check that the new image reports the manifest's build commit (Q3: in the release after the one that ships this; only the optional key in the parsers is built now).
- Reading the version from the log of the check pod (the digest fixes the content; the operator copies no log), and a check on nodes that do not host a server yet (section 14).
- A second approval path from the console to the resource (the console never writes the custom resource).
- Any automatic mode (K-m), any rollback, any change of the PostgreSQL major.

## 9. Increments and order

1. This design and the ADR. 2. Control plane: `clusterupgrade` kind, steps, await, marker, golden, tests. 3. `upgradesvc` and `upgradebackend`: variant facts, start, status, kinds accepted by pause, resume, cancel; the agent's `orchestrator`; `kingresd` registration. 4. REST: contract, generated types, handlers, console, `kingres-cli`. 5. Operator: closed table, REST calls, driver, the state machine, the template release, tests. 6. Documents: guide, CHANGELOG, worklog. 7. Owed: the kind test and the Docker image build (needs a heavy slot).

## 10. Compatibility with the released 0.3.0

The released contract, migrations, extension versions and the package run are byte-identical. A `kingresd` of 0.3.0 that reads a task of the new kind does not exist (the kind is created only by a version that has it); a mixed cluster during the *manual* step into this version never has an image run. A leader that is replaced during an image run by a server that is on the old version cannot happen: the run starts only when every server reports `imageRun` (the preflight reads it per server; a server that does not report it blocks P3).

## 11. Owed tests (heavy)

`deploy/test/upgrade/test-operator-upgrade.sh` for kind (written, **not run**; a slot is needed): three servers on the older image, the approval, the run, the operator killed after each deletion, a pod deleted by hand during the run, an image that cannot be pulled, a downgrade, a missing confirmation; on PostgreSQL 18 and 19. The pair of images is built from the release tags of two versions that both carry the run, so it cannot run before the release after this one exists, or with two images built from this branch with different `kingres_version`.

Also owed on kind (2026-12-06): (a) `update.imageCheck: Pod` with the chart value `imageCheck.enabled=true` on both majors: a check on every node that hosts a server passes with a good digest, and fails with a digest that does not exist (the cluster stays `Staged`, `UpdateBlocked` / `ImageCheckFailed`, no run); the admission policy refuses a pod of another repository and a pod with a volume; (b) from an application pod in another namespace, `psql "host=<name>-client.<namespace>.svc dbname=... sslmode=verify-full sslrootcert=ca.crt"` connects to a cluster of the operator and of the chart on both majors (a cluster created by the 0.4.0 image).

## 12. Questions for the project owner, and the answers

**Decided by the owner on 2026-12-06.** Every answer below is the owner's; where it differs from the recommendation, the answer stands.

| # | Question | Recommendation | Decided by the owner on 2026-12-06 |
|---|---|---|---|
| Q1 | The release line: 0.3.1 or 0.4.0? | **0.4.0** (section 13) | **0.4.0.** The branch is for the 0.4.0 line; section 13 and the documents say so |
| Q2 | May the operator call `fetchUpgradeRelease` when `fetchEnabled` is already on, or must the release always be put in the store by a person? | Call it only when `fetchEnabled` is on; never change the setting | **Yes, as recommended.** The operator calls it only when `fetchEnabled` is already on and never changes the setting (4.5) |
| Q3 | Add an optional `build_commit` to the signed manifest so that `Wait` checks that the new image is the release's? | Yes, in the release after the one that ships this, optional in the parsers first | **Yes, as recommended:** `build_commit` goes into the signed manifest in the release **after** the one that ships this. Built now: only the optional key in the strict parsers (4.3); no `Wait` check |
| Q4 | Publish the registry digest of each release image in the release notes and the signed note? | Yes | **Yes.** The release helpers produce and record the Docker Hub and ghcr.io digest of every release image, in the release notes and in the signed note (section 15) |
| Q5 | The await timeout | 30 minutes, then the run pauses | **30 minutes, then the run pauses** (4.2; `DefaultAwaitTimeout`, tested) |
| Q6 | Is `kingres_admin` acceptable for the operator's account? | Keep | **Keep `kingres_admin`.** A narrower role is a separate change of the role model |
| Q7 | The operator never pauses, resumes or cancels, and never rolls back | Confirm | **Confirmed** (6.5, the closed table) |
| Q8 | `update.imageCheck: Pod` stays unbuilt in this increment | Confirm | **Not as recommended: build it in 0.4.0.** Designed in section 14 and implemented |
| Extra | (not a question) the PostgreSQL server certificate on port 5432 | | **The certificate names the client Service too**, so that an application can use `sslmode=verify-full` from 0.4.0 (section 16) |

## 13. Does it fit 0.3.1?

**Decided by the owner on 2026-12-06: it belongs in 0.4.0.** The reasons that were given: the 0.3.x line is a patch line (the 0.2.x patches kept the contract byte for byte and added no task kind); the upgrade into the first release that has the run is manual in any case, so a 0.3.1 would give no one an operator upgrade before 0.3.1 to 0.3.2; the end-to-end proof (kind on both majors, the operator killed after each delete) is heavy; and the change touches the preflight and the task kinds of the upgrade that 0.3.0 has just released. The first operator-driven upgrade is therefore from 0.4.0 to the release after it. The contract revision is a placeholder (0.91.0) and the migration number a placeholder (0990); the coordinator numbers both at the merge.

## 14. `update.imageCheck: Pod` (built in 0.4.0)

The failure to avoid is an `ImagePullBackOff` after the first server was restarted (kubernetes-phase21.md 15.2). With `update.imageCheck: Manual` (the default) the guide gives a command and the run's own await timeout is the net. With `Pod` the operator makes the check itself, **before the start**, so that a node that cannot run the image stops the update while nothing was touched.

**When.** In the pass that carries a staged update, after the approval is complete, the release is in the store and the preflight of `kingresd` has passed, and **before** `startUpgrade`. A refused or blocked update never creates a pod.

**Which nodes.** The nodes that host a pod of this cluster now (the `spec.nodeName` of the pods of the cluster), one check pod per distinct node. A new pod can later land on another node (a re-schedule); the run's await timeout stays the net for that, and the guide says so.

**What the pod runs.** One container of the image the template will get: `builder.Image` of the target version and the approved digest (`repository:<version>-pg<major>[-variant]@sha256:...`), the pull policy and the `imagePullSecrets` of the cluster's own template, and the command `/opt/kingres/bin/kingresd -version` (it prints the version and exits; nothing is opened, nothing is mounted). The pod is pinned to the node by `spec.nodeName`, so the kubelet of that node pulls the image, which is what is being checked. No volume, no service account token (`automountServiceAccountToken: false`), no service links, no host namespace, no host port, the same non-root user and the same container security context as the servers (read-only root, no privilege escalation, all capabilities dropped, runtime default seccomp), requests of 10m and 16Mi and a memory limit of 64Mi, `restartPolicy: Never` and `activeDeadlineSeconds` equal to the timeout. The pod is named `<cluster>-imgchk-<revision>-<8 hex of the node name hash>`, carries the labels `app.kubernetes.io/component: image-check` and `db.kingresdb.com/update-revision`, and has the resource as its controller owner, so deleting the resource deletes it.

**Which digest, and what passes.** Without a digest in `spec.image.digest` the check is refused ("a tag alone is refused" holds already: the approval needs the digest). A node passes when the pod ends `Succeeded` (exit 0 of `kingresd -version`) **and** the `imageID` of the container status names the approved digest (a runtime that reports no digest in `imageID` passes on the pod's success, because the image was asked for by digest and a runtime refuses another content). The version string is not compared with a log: the operator copies no log (K6) and the digest fixes the content. A pod that ended `Failed` with a placement reason (`OutOfcpu`, `OutOfmemory`, `OutOfpods`, `NodeAffinity`, `Evicted`, `UnexpectedAdmissionError`, and the like) is reported as a problem of the node's state, not of the image, and still fails the check (nothing is started, the check is repeated). A pod that is Pending on a node that does not exist or does not answer ends with the timeout. A node fails when a container waits with `ErrImagePull`, `ImagePullBackOff`, `InvalidImageName`, `CreateContainerConfigError`, or `ErrImageNeverPull`, when the pod ends `Failed`, when the timeout (**10 minutes**) passes.

**Failure means no start.** Any failing node gives the condition `UpdateBlocked` with the reason `ImageCheckFailed` and a message that names each node and its reason (the container's own waiting message, which is the registry's answer and holds no secret), the update stays `Staged`, and **no `startUpgrade` is sent**. The failed pods are deleted and the check is repeated no sooner than **2 minutes** later, so a person who fixes the registry or the pull secret needs to do nothing else.

**What is remembered.** `status.update.imageCheck` (`phase` `Running`, `Passed` or `Failed`; `revision`; `imageDigest`; `startedAt`; `finishedAt`; `message`). A pass counts for the staged revision, the digest and **one hour**; after that it is repeated before the start. The record is cleared when the update ends or a new revision is staged. The check pods are deleted as soon as the result is recorded and again when the update ends.

**Before it makes a pod (review L5, round two).** The operator reads the `ValidatingAdmissionPolicy` `kingres-operator-image-check` and its `ValidatingAdmissionPolicyBinding` by name (both are cluster-scoped, so the chart renders the one cluster-scoped grant it has: a ClusterRole with `get` on that one policy and that one binding, only with `imageCheck.enabled`). A missing policy or binding, one that cannot be read, a policy without `failurePolicy: Fail` or without a validation, a binding that does not bind that policy with the action `Deny`, a binding whose namespace selector does not select the namespace of the cluster (evaluated against the label `kubernetes.io/metadata.name` only), or a cluster that does not serve the API at all (`no kind match`) gives `UpdateBlocked` with the reason `ImageCheckPolicyMissing` and no pod is made.

**What the policy confines (review M1, round two).** An allow-list made of refusals, because CEL on a typed object cannot iterate the keys it does not know and there is no field-presence test that is complete for a Pod: the policy therefore names every field of Pod v1 of Kubernetes 1.35 (the chart's `kubeVersion`) that could change what runs or where, and a field that a later Kubernetes adds is not covered until it is added (a step of every Kubernetes upgrade of the project; the CEL test lists the rules). It requires: one container whose command is exactly `/opt/kingres/bin/kingresd -version`, no args, environment, envFrom, ports, probes, lifecycle, mounts, devices, working directory, stdin, tty, resize policy or container restart policy; no volume, no service account token, the default service account, no priority class and no priority but 0, no tolerations except the API server's two (not-ready, unreachable, NoExecute), no node selector, affinity, runtime class, host aliases, DNS config, readiness gates, overhead, topology constraints, scheduling gates, resource claims, hostname, subdomain, pod-level resources, `hostUsers` or `shareProcessNamespace`, `os` linux, the default DNS policy and scheduler, an active deadline of at most 600 seconds; the pod security context of the builder (non-root, user and group 10001, seccomp RuntimeDefault, and none of AppArmor, SELinux, Windows options, sysctls, fsGroup, supplemental groups) and the container security context of the builder (the same, no privilege escalation, a read-only root file system, all capabilities dropped, procMount Default); a cpu and a memory limit; exactly the six labels, the three annotations (the node, and the two that keep a service mesh from injecting a sidecar) and the one controller owner (a KingresCluster) of the builder, a name that begins with the cluster name and `-imgchk-`, no finalizer; an image of a listed repository with a digest; pull secrets only from `imageCheck.pullSecrets`. A cluster whose default priority class is set by a `globalDefault` PriorityClass gets `priorityClassName` filled in by the API server and its checks are refused by the policy (the message says so): the answer is `imageCheck: Manual`. `builder.ImageCheckPod` makes exactly such a pod, and a cel-go test (`imagecheck_policy_test.go`) evaluates the rendered expressions against it, against the pod with the API server's defaults and against one mutant per rule and per field, each refused with the full message of its rule (and every rule has a mutant). The cost and the typing of the expressions on a real API server are owed on kind.

**Pull secrets (third review).** The ServiceAccount admission plugin copies the pull secrets of the default service account into a pod that has none, which the rule on pull secrets would then refuse. The choice: the operator names the pull secrets on the check pod itself (the cluster's own `spec.image.pullSecrets`, or else those of the default service account of the namespace, read by the operator; the Role already may get service accounts), so admission adds nothing, and the policy allows exactly the names of `imageCheck.pullSecrets`. A secret that is not listed makes the policy refuse the pod (`ImageCheckRefusedByPolicy`, the message names the rule); the person adds the secret to `imageCheck.pullSecrets` of the operator chart.

**Priority classes (third review).** A cluster with a `globalDefault` PriorityClass gets that class and its value written into every pod by the API server. `imageCheck.allowedPriorityClasses` (default none) and `imageCheck.maxPriority` (default 0) of the chart allow them: the pod may have no class, or a listed one, and no priority above the maximum.

**Resources and defaults (third review).** The container has exactly the requests (10m, 16Mi) and limits (100m, 64Mi) of the builder, no other key; the termination message path and policy are the defaults and the pull policy a standard one. A LimitRange that adds a default (for example ephemeral storage) therefore makes the check fail closed.

**Mutating webhooks and meshes.** A mutating webhook that adds labels, annotations, environment, volumes or containers to every pod (a sidecar injector, a secret injector) changes the check pod and the policy refuses it: it fails closed, with the message of the rule. Exclude the check pods from such a webhook by their label `app.kubernetes.io/component: image-check` (the pod also carries `sidecar.istio.io/inject: "false"` and `linkerd.io/inject: disabled`), or use `imageCheck: Manual`.

**What the presence check is.** The reading of the policy and of its binding (above) is a configuration sanity check: it finds a chart that was changed or a policy that was removed by mistake. It is not a defence against someone who can write the policy (a cluster administrator can also change the operator's Role); the policy narrows a bug or a stolen token of the operator, not that. The namespace selector of the binding is understood only for the label `kubernetes.io/metadata.name`; a selector on any other label is refused (`ImageCheckPolicyMissing`).

**The server that a leader adds (third review).** The second ask of the leader carries an explicit signal (`serverNamesOnly` in the body of `/bootstrap/prepare`); the passive server remembers nothing between calls, so an add that was aborted leaves no trace and the next add asks for the full set. The 422 of the introduction is the same problem type for every refusal of a request, so the leader retries once on any 422 and returns the refusal of the second request.

**A refusal of the create** is told apart: a 403 Forbidden or 422 Invalid whose message names a `ValidatingAdmissionPolicy` is `ImageCheckRefusedByPolicy` (with the server's message, which names the rule; the API server answers the denial of a validation that has no `reason` with 422), any other 403 is `ImageCheckNotAllowed` (the Role lacks the verb).

**RBAC.** The operator's Role has no `create` on `pods` today (no pod is created by the operator itself, K4). The chart value `imageCheck.enabled` (default **false**) adds exactly the verb `create` on `pods` and, together with it, renders a `ValidatingAdmissionPolicy` (CEL, no webhook) that lets the operator's service account create **only** a pod that has one container, no volume, no service account token, no host namespace, no host port, no privilege and no added capability, a node name, the restart policy `Never`, the label `app.kubernetes.io/component: image-check`, and a container image that starts with the repository of the chart value `imageCheck.imageRepository` (default `kingres/kingres`) and has a digest. The binding covers the namespaces of the managed clusters. `update.imageCheck: Pod` on a resource while the chart does not allow it gives `UpdateBlocked` with the reason `ImageCheckPolicyMissing` (the operator may not read the policy: "install the operator chart with imageCheck.enabled=true"); a policy in force while the Role lacks the verb gives `ImageCheckNotAllowed`; the update does not start. The operator also reads and deletes pods already.

**What it widens, said plainly.** With `imageCheck.enabled` the operator can create a pod of the policy's shape in its namespaces (a short-lived pod that runs `kingresd -version` of an image of the chosen repository). The policy narrows a bug or a stolen token, not the operator's own code (Th10); the render test and a CEL test say what it allows.

**Not built:** reading the version from a log; a check on nodes that do not host a pod yet; a check of the node's architecture beyond what the pull and the run prove.

## 15. The registry digest of every release image (Q4)

**What cannot be done.** The digest that a registry gives an image is known only after the push, and the release (the checksums, the manifest, the notes) is written before the push. So the digest cannot be a line of `kingres-SHA256SUMS`. It is a **second signed list**, made after the push, with the same key:

- `kingres/packaging/release/registry-digests.sh` (new) reads the digest of every release tag from Docker Hub and from ghcr.io (`docker buildx imagetools inspect`; the command is replaceable for the test), for the server image of each major and the operator, refuses a digest that is not `sha256:` and 64 hex characters, refuses a tag whose content **differs** between the two registries (one release image has one digest), and writes `kingres-image-digests` (the format of the sums: the digest without `sha256:` and a name made from the reference, so that the tools that sign and check the sums work unchanged), `kingres-image-digests.note` (signed with the release key and verified at once) and `IMAGE-DIGESTS.md` (the lines for the release notes, with `spec.image.digest` ready to copy).
- `release.sh` prints the step (step 6 of its manual steps), `docs/dev/releases.md` has the section "The registry digest of every image", and `packaging/test/test-registry-digests.sh` tests the script (both registries, signature, mismatch, malformed digest, a registry that does not answer, no overwrite); `test-release.sh` runs it.
- The first release that has it is the one after this branch lands; 0.3.0 and earlier have no list.

The digest is the anchor of the **image**; the manifest is the anchor of the **release** (3, 4.3). Recorded as a reading of the owner's answer, not a question: "in the signed note" means a signed note of its own, because the first note cannot hold a digest that does not exist yet.

## 16. The PostgreSQL server certificate names the client Service (extra decision)

The certificate that the cluster's own CA issues for port 5432 names the pods only (`<pod>.kingres-hl.<namespace>.svc` and the short forms), so an application that connects through the client Service (`<name>-client`) could use `sslmode=verify-ca` but not `verify-full`: the name it dials is not in the certificate. From 0.4.0 the certificate also names `<name>-client`, `<name>-client.<namespace>`, `<name>-client.<namespace>.svc` and `<name>-client.<namespace>.svc.cluster.local`, and the guides say that `verify-full` works against the client Service. An existing cluster gets the new names when its certificates are next issued (a rotation, or a scale that issues a new pod's certificate): the guide says how to force it.

**How it is made.** The setting `certificate-dns-names` (`KINGRES_CERTIFICATE_DNS_NAMES`, comma separated, at most 8 host names) of `kingresd` adds names to the PostgreSQL server certificate besides the server id and `localhost`. The operator (`builder.ClientServiceDNSNames`) and the `kingres-cluster` chart set it to the four names above in the StatefulSet, the same value on every pod. The names are in three places and must agree: the certificate request of the server (`Service.RequestNames`, used when the first server creates its certificate, when a joining server prepares and when a server renews), and the names that the CA's server vouches for when it signs (`Service.CertificateNames`, used by the first server, by `introduce` of a joining server and by the renewal in `membership`). `pki.CA.Sign` signs only the names that the request names **and** the signer allows, so a request with a name that the signer does not have is refused: a cluster whose servers are on 0.4.0 but whose CA server is not yet would see renewals of the other servers refused until the CA's server runs 0.4.0 (the retry interval of the renewal job applies; the certificates in use stay valid). The bootstrap certificate of the internal listener does not carry the names. The existing certificates are not reissued by the upgrade.

**The names in a mixed-version cluster (review M4, round two).** A request that names more than the CA allows is refused by the CA (422); the requester asks once more with its own names and logs "the request with the extra certificate names was refused; retrying with the server names only", and the next renewal tries the full set again. This covers the join of a server through its own call, the renewal through the leader, and a server that a leader adds (`/bootstrap/prepare`: the new server is passive, so the leader asks it again after the refusal and a second ask before an install is answered with the server names only). The renewal that an administrator starts from the leader (the leader asks the server for its request) has no second ask and is refused until the CA's server is upgraded.

**Documents.** `docs/guide/kubernetes.md` says that `verify-full` works from 0.4.0 and when a server gets the names. The guide `kubernetes-howto.md` (on the branches `031-k8s-docs` and `031-k8s-fixes`, not on this one) has two lines that say `verify-ca` or a pod name (the paragraph "TLS to PostgreSQL" and the troubleshooting row for `certificate verify failed`): they must be changed at the integration, to say that `verify-full` works against `<name>-client` from 0.4.0 and still `verify-ca` before.

## 17. The exit of a failed image upgrade is roll-forward (2026-12-08, owner decision through the coordinator)

A failed or stopped image run (`cluster.upgrade.image`) has no restore of the cluster as its exit and no operator rollback. The exit is **roll-forward**: fix the image (or the cause), and run the image upgrade again for the same target (the state `mixed` allows a run for its own target). The exit of the package run through a restore of the cluster (phase 22, 6.3) does not apply: a cluster restore is not available in a container (phase 22 design 24a), and the exclusion refuses a restore of a cluster beside an unfinished image run in the system database and in the memory store alike (KX015, migration 0054). The refusal of 24a itself is not built; the exclusion is the guard until it is.
