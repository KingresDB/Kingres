<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Plan of the cluster tests of phase 21 (kind and k3d)

Not run yet. Everything in this folder is offline: it renders, lints, validates against the Kubernetes schemas and runs unit tests with fakes. This file says what the cluster tests must settle, in the order to run them, with what each one needs. The test ids are those of [the design](../../../docs/design/kubernetes-phase21.md) section 21; the claims that were written down as "[Needs verification]" are listed at the end, so that a run cannot pass without settling them.

## Before anything

- The machine: free space on `C:` and in WSL checked first (the scripts refuse under 30 GB); one Docker build at a time across all lines of work; no cluster test while two other lanes run cluster tests; a private copy of anything shared; no `pkill`. Each test makes its own kind cluster and removes it. Three pods of 2 GiB need about 8 GiB of memory for the kind nodes and images.
- Tools (pinned, with digests, in `TOOLS.md`): `helm`, `kubeconform`, and to add the same way: `kind`, `kubectl`, and for the k3d run `k3d`. Their archives are fetched from the official URL first, a mirror only when it does not answer, and the digest of the project is checked before use.
- Images, built locally and loaded into kind (no push, no registry): `kingres/kingres:<version>-pg18` and `-pg19` (`packaging/docker/build-image.sh`; amd64 only), and the operator image (`kingres/operator:<version>`, a `FROM scratch` image of `cmd/kingres-operator`, still to be written: `kingres/operator/scripts/build-image.sh`). The chart's default tag is `0.3.0-pg<major>`; until the release, load the images under that tag.
- Kubernetes versions: the oldest and the newest of the three newest minors (`kubeVersion >= 1.35`, schemas checked for 1.35 to 1.37), on kind; one run on k3d. A CNI that enforces NetworkPolicy (Calico or Cilium) for T11 and T17: kind's default does not.
- Both majors for every test that touches the server (pg18, pg19).

## Order

1. **Spikes on the unchanged image, with hand-written manifests (no product code).**
   - S1: delete a pod and read the symptoms of its new IP (replication and node connections fail until a membership change). Decides that K21-C3 is a precondition.
   - S2: the time of a stop of a pod with a large shared buffers and a checkpoint (bound of about 135 s; the default of 180 s).
   - S5 and T8: a cold start of all pods with `OrderedReady` and with `Parallel`.
   - S8: memory and disk that a run needs on this machine, and the time of each test.
2. **The chart alone, on the oldest and the newest Kubernetes.**
   - Install with `kubectl`-made Secrets; the Job `kingres-operator form` forms three servers (needs the operator image). T3 (the id of each pod resolves from every other pod, also a not-ready and a terminating one), T2 (stop and start all pods: exit codes 0, no crash recovery), T4 and T33 (the Job killed at each step: one cluster of three, `initCluster` once), T5 (the record deleted: adoption, no second `initCluster`; the record kept and the pods empty: the Job stops), T6 (the manual scale-down by drain, the claim kept), T9 (a parallel hash join over 64 MiB in `/dev/shm`), T10 (the memory limit read as the server's memory: waits for K21-C2 in the image), T11 (the pod is admitted in a namespace that enforces Pod Security "restricted"), T12 (storage: the default provisioner and a block class; a volume that ignores `fsGroup` gives the documented failure), T15 (the token vectors: the init container, the Go derivation, a token file that `kingresd` keeps across restarts, a short file replaced), T16 (no plain HTTP on 8091; a wrong name or CA is refused; the console through `<release>-console` with and without affinity), T17 (a pod elsewhere and a pod in the namespace without the labels reach none of 8091, 8092, 5432; a promotion works with the policy on), T18 (what the Job's role can read, with `kubectl auth can-i`), T19 and T19a (no secret in any log, event or note; a pod that the StatefulSet does not own gets no token; two pins that differ: `PinMismatch`, nothing sent), T22, T23 (every scenario ends by listing the claims: none deleted), T28, T32 (a stopped node: the pod stays `Terminating`, nothing force-deletes it, the failover works, the node returns), T34, T36 (the escrow: pending until a standby of the map group is ready, then complete; a person fails the map group over after the loss of pod 0's claim).
   - T37 (the console Ingress): ingress-nginx on kind and Traefik on k3d, each with its preset; eleven sign-ins by different people in a minute with the trusted proxies set (needs K21-C10 in the image) and without; a forged `X-Forwarded-For` ignored; the Ingress absent before the formation completes.
   - T1, T14, T27: need K21-C3, K21-C7 and a long crash recovery.
3. **The operator, on the same clusters.**
   - T24 and T25 (the operator killed at each step of a formation, a scale-up and a scale-down: no step done twice with another effect; the unit tests of `internal/controller` and `internal/formation` already kill the Job at every call, this repeats it on a real API server and a real kingresd), T30 (the chart alone starts no controller; an operator installed later does not touch an unlabelled cluster; a chart-made object in the namespace blocks the operator, it does not take it over), T31 (the audit log of `kingresd` shows every call under `k8s_operator`), T21 (kill the pod of a primary: the operator only waits), T26 (a memory-limit change is staged, no pod restarts), T18 (as the operator: no verb on claims, no `pods/exec`, no `list` of Secrets; a test shows what it can do through a pod, Th10).
   - The CRD against a real API server: the CEL rules that `crd_test.go` checks offline, with `kubectl apply` of good and bad objects, and the immutable fields on update.
   - TLS in operator mode: the certificate verifies from another pod and with `kingres-cli` and the CA of `<name>-ca`; the leaf is renewed by moving the clock of the operator, not of the cluster.
4. **The upgrade (T7, T35)** waits for phase 19's image variant (A1 to A4); until then the test is that the operator says `UpgradeUnsupported` and changes nothing.

## What must be settled by a run (the open claims of the design)

| Claim | Where it is assumed | Test |
|---|---|---|
| Hook objects (the account, role, binding and config of the Job) are deleted after all hooks of the phase, not right after their own creation | chart `formation.yaml` | T4 |
| `helm uninstall` leaves the claims, the Secrets and the Ingress hook | chart README | T23 |
| `/healthz` is served only after the instance is resumed; the startup probe's 300 s is enough | chart probes | T27 |
| The headless Service keeps the name of a terminating pod | design P2 | T2, T3 |
| `fsGroupChangePolicy: OnRootMismatch` leaves the data directory acceptable to PostgreSQL | chart | T12 |
| Probe traffic is not blocked by the NetworkPolicy of the CNI used | chart | T11 |
| `/dev/shm` of 1 GiB and `/tmp` of 1 GiB are enough; the memory they take is inside the limit | chart | T9, T10 |
| The Pod Security Standard "restricted" admits the pod | chart | T11 |
| `updateRole` of one's own password by a `kingres_admin` session (rotation) | design 16.5 | T19 |
| The presets of the console Ingress (annotations of ingress-nginx and Traefik) | chart | T37 |
| A server that left the cluster resets itself and an empty pod is re-seeded by a restart | formation, scale-up of a re-added server | T6, T4 |
| `getCaEscrow` says `complete` only with a ready standby of the map group | controller conditions | T36 |
| The fields the operator reads and sends match the running `kingresd` (the contract tests check the schema, not the server) | `internal/kingres` | every formation test |
| The closed table is enough: no other REST operation is needed by a scale or a formation | `internal/kingres/ops.go` | T4, T6 |

## What to record from each run

The versions (Kubernetes, kind, k3d, the CNI, the images with their digests), the commit, the free space before and after, the time of each test, and for every failure the log of the pod, the events and the status of the resource. Secrets are not in the record. A failing test holds back the release (design 23, step 14).
