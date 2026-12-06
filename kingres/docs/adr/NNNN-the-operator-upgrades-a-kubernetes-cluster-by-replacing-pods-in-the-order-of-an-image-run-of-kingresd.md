<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR NNNN: The operator upgrades a Kubernetes cluster by replacing pods in the order of an image run of kingresd

- Status: Accepted (decided by the owner on 2026-12-06; the number is a placeholder, the coordinator numbers it at the merge)
- Date: 2026-12-05; accepted 2026-12-06
- Source: [../design/kubernetes-upgrade-image-run.md](../design/kubernetes-upgrade-image-run.md); [../design/kubernetes-phase21.md](../design/kubernetes-phase21.md) section 15 (A1 to A4, R-P21-4); [../design/cluster-upgrade-phase19.md](../design/cluster-upgrade-phase19.md); ADR 0053 (Kubernetes is a chart and an operator that leave failover to kingresd)

## Context

In 0.3.0 an upgrade on Kubernetes is manual (R-P21-4) and the operator reports `UpgradeUnsupported`: phase 19's run installs signed packages through a root helper and refuses a cluster with a server that runs from the image. On Kubernetes the image is replaced, not a package. `kingresd` must stay the only authority over the cluster (ADR 0053): the order of the servers, the preflight, the pause and resume, the migration, the extensions and the exclusion by the state `mixed` are phase 19's and must not be written a second time in the operator.

## Decision

1. **A second task kind, `cluster.upgrade.image`, built by the same code as `cluster.upgrade`.** Its frozen step list has no `Receive and verify`, and `Install on <server>` is `Await image on <server>`; every other step is the package run's. The package run, its list and its operations do not change.
2. **The await step publishes what it waits for** (the server and the identity of the attempt) in the task, and ends when that server's own `kingresd` reports the target version. It pauses after a timeout. It is a guard: it is empty while the run is paused, cancelled, failed or done.
3. **The operator is the hands.** After an approval by a person (the confirmations of the start request, the target version typed, the image digest) and a passing preflight, it starts the run with `driver: operator`, lets the template take the new image once the run has set the state `mixed`, and deletes only the pod that the run awaits, only when the guards of the design hold, never forced. It never chooses an order, never pauses, resumes or cancels, never rolls back and never answers a confirmation.
4. **Image servers are not started from the console or the CLI.** They are refused with the pointer to the resource.
5. **The REST contract grows additively** (`driver`, `approvedBy`, `imageDigest` on the start; `imageRun`, `variant`, `awaiting` on the status; `fromImage`, `orchestrator` per server). No migration.
6. **The first upgrade into a version that has this is manual**, because the run is a kind of the running version.
7. **`update.imageCheck: Pod` is built** (owner, 2026-12-06): before the start the operator runs a short-lived pod per node that hosts a server, with the approved image digest, and a failing node means no start. It needs the verb `create` on `pods`, which the operator chart grants only with `imageCheck.enabled` and then together with a `ValidatingAdmissionPolicy` that narrows what the operator's account may create (design section 14).
8. **The PostgreSQL server certificate also names the client Service** (owner, 2026-12-06, an extra decision of the same day), so that `sslmode=verify-full` works through it (design section 16).

## Consequences

- One implementation of the rules of an upgrade. A change to the run's tail is made once.
- The operator's closed table of operations grows by six, and its forbidden list by eight.
- The trust anchor of the image is the digest the person approves; the release's manifest is verified by `kingresd` as for packages. A build-commit check needs a manifest field that does not exist yet; it comes in the release after the one that ships this (Q3).
- No automatic rollback; the way back is the backup that the person confirmed.
- The end-to-end proof needs kind runs on both majors with the operator killed after each deletion; it is written and owed.
- The owner answered the questions Q1 to Q8 on 2026-12-06 (design, section 12): release 0.4.0 (not 0.3.1); the operator fetches a release only when `fetchEnabled` is already on and never changes it; `build_commit` goes into the signed manifest in the release after the one that ships this (only the optional key in the strict parsers is built now); the registry digest of every release image is published in the release notes and in the signed note; the await timeout is 30 minutes and then the run pauses; `kingres_admin` stays the operator's account; the operator never pauses, resumes, cancels or rolls back; and `update.imageCheck: Pod` is built in 0.4.0.

## Alternatives considered

- **The operator replaces pods by its own rule (standbys first, a status read between)** as the first draft of the Kubernetes design said. Not chosen: it copies phase 19's waits and refusals into a second program and drifts from them; phase 19's design dropped "standbys first" because every server holds a primary in the chained placement.
- **A StatefulSet `RollingUpdate`** with a partition. Not chosen: the controller replaces from the highest ordinal and waits for `Ready`, not for the standbys in sync, and it would restart the manager leader's pod at any position (R2 of the Kubernetes design).
- **One step list for both variants (a flag in the existing kind).** Not chosen: the step list of `cluster.upgrade` is a compatibility contract; a changed list is a new kind.
- **A helper in the image.** Not chosen: the image has no root and no package manager, and the pod, not the process, is what is replaced.
