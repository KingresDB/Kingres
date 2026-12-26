<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0086: The change data capture runner runs as a sidecar container of every server pod

- Status: Accepted (2026-12-22: the owner accepted every recommendation of section 17 of the design; numbered 0085 in the draft, renumbered because 0085 is the ADR of issue 99)
- Date: 2026-12-18
- Source in architecture.md: phase 25 (change data capture, item 10 "Kubernetes: not in the first release") and phase 21 (KingresDB on Kubernetes); the design is [../design/cdc-kubernetes.md](../design/cdc-kubernetes.md)
- The number is the next free one on this branch (the last is 0084) and is taken again at the merge.

## Context

Phase 25 (released in 0.5.0) mirrors six kinds of source into a cluster. For MySQL, MariaDB, SQL Server, Oracle and Db2 the reader is a Java program with Debezium and a JDBC driver, **the runner**, which holds the source's credentials in memory and is started by `kingresd` by connecting to a Unix socket on the same server (`cmd/kingresd/cdc_debezium.go`). On a host systemd makes the socket and starts one JVM per connection as a user of its own with a sandbox; in a container the `-cdc` image variant does the same with a root launcher (`packaging/cdc/`).

The guide and the phase 25 design say that Kubernetes is not supported. The pod of phase 21 runs non-root, with every capability dropped, a read-only root file system and one regular container (`operator/internal/builder/statefulset.go`), so neither the unit nor the root launcher of the `-cdc` variant can be used in it. The code has no refusal of mirrors on Kubernetes; the documented answer is not implemented (design section 2, F1), and two things the runner needs, the per-server capability report and the package check, do not work as read (F2, F3; to be confirmed by the main session).

Source credentials must not leave the credential store; user-supplied JDBC drivers must not be uploadable; the operator must stay out of the data path and restart nothing but an image run, with no rollback (ADR 0053, ADR 0075).

## Decision

If the owner accepts this draft, KingresDB 0.6.0 does the following.

1. **The runner runs as a sidecar container, `cdc-runner`, in every server pod** when `spec.cdc.enabled` (chart: `cdc.enabled`) is on. It has its own slim image (`kingres/cdc-runner:<version>`, amd64, name open), its own non-root user, the pod's security context and no access to the data volume. The launcher of the `-cdc` variant gets a supported mode that does not drop privileges, because the container boundary replaces the drop. `kingresd` connects to a Unix socket in a shared `emptyDir`, so the protocol, the frames and the keeper of phase 25 do not change.
2. **The runner is not in the server image and not in a separate Deployment.** The `-cdc` variant (root entrypoint) is never used on Kubernetes.
3. **Drivers** come in a derived runner image (the primary way, with `kingres-cdc-driver` run in the build) or through an init container that downloads each file from an `https` URL and refuses a SHA-256 that differs from the one in the resource. There is no upload and no ConfigMap path. The digest recorded by a mirror and compared per server stays as it is.
4. **Source credentials stay in the credential store**, entered through the console, REST or the CLI. No source password is in the resource, a ConfigMap, an environment variable or a Helm value, and the operator creates no source. An optional `secrets.keySecret` puts the store's root key in a Kubernetes Secret mounted into `kingresd` only.
5. **The resource and the chart grow additively**: `cdc.enabled`, `cdc.runner.{image,digest,heapMB,maxRunners,resources,stateSize}`, `cdc.drivers[]`, `cdc.egress.{restrict,allow}`, and a status block with conditions. With `cdc.enabled` false the pod is byte-identical to 0.5.2. A change of any of them is **staged** (`RestartRequired`); the operator restarts nothing for it and refuses to stage a disable while the product reports active mirrors.
6. **An update approval carries two digests** (`imageDigest` and `runnerImageDigest`); the operator patches both into the template together; there is still no rollback and the way back is roll-forward.
7. **Egress is the user's.** The default policy stays as it is (no egress rules); an opt-in `cdc.egress.restrict` adds rules; the preflight notes that the source sees a pod address that changes. The guide names the ways to get a stable egress address.
8. **The base defects are fixed first** (capability gate, per-server report, `runner_memory_unavailable`, the unimplemented container refusal), on hosts too, and the replica id and slot name become unique across clusters if the owner agrees (open question 8 of the design).

## Consequences

- Mirrors of every kind can run on a cluster formed by the chart or the operator without a new protocol, a new privilege or a change of the owner decisions of phase 25.
- A second image is built, published (Docker Hub and ghcr.io), pinned by digest and listed in the signed checksums with every release, and every Java security fix (P25-4, the 14-day limit) now rebuilds it as well.
- Every pod carries a container that is idle until the leader lands on it; the pod's memory request grows by the sidecar's floor (about 2.2 GiB with the proposed defaults).
- The runner shares the pod's network namespace, so the kernel address filter of the host unit (loopback, link-local) has no equivalent; authentication on every local port stands, the data volume is not mounted in the sidecar, and the guide says so. Trial K-T8 must pass before the claim is made.
- The source's firewall still cannot name a pod address that changes at every recreation (the reason phase 24 gives); the project documents the way out and does not build one.
- The first upgrade into the version that has the sidecar is manual for the sidecar: the CRD is applied before the operator, then the person restarts the pods once.
- A mirror cannot be moved between clusters (no export), so migrating a host mirror means a second mirror of the same source into the new cluster; two clusters can collide on the replica id and the slot name until open question 8 is answered.
- Documentation, the wiki, the console's Mirrors page and `kingres-cli` (`cdc servers`) follow; the row "Kubernetes" of section 22 of the phase 25 design is replaced by a pointer to the design.

**[Needs verification] items the decision depends on**, each with a trial in section 15 of the design: the peer check across containers (K-T2); a failing sidecar must not make a pod not ready, which also decides regular container or native sidecar (K-T6); the egress policy per pod on a CNI that enforces it (K-T7); what the sidecar can reach on loopback (K-T8); the base defects F1 to F3 on a real package install. If K-T6 fails with no fix, the sidecar becomes a question to the owner (the separate Deployment of question 1 b); if K-T8 shows a loopback port that accepts without a credential, that port is a defect to fix before release, not a reason to weaken the check.

## Alternatives considered

- **The `-cdc` image as the server image.** The root entrypoint, `CAP_SETUID` and `CAP_SETGID` contradict the pod's security context, the JRE would be in every server image and in `kingresd`'s memory limit, and the image variant enum and tag grammar would change.
- **A separate Deployment reached over the network.** It gives one stable egress identity and its own network policy, but it needs a new transport (the runner refuses TCP by design), authentication of both ends and the credentials crossing the network, and the leader moves between servers. Kept as the answer if the egress identity becomes the main requirement.
- **A pod or Job per mirror made by the operator.** The operator would need `pods/create` and sit on the path of every mirror start, against K7 of phase 21.
- **Drivers in a Secret or ConfigMap.** An object is limited to about 1 MiB; the drivers are several MiB.
- **An upload of drivers through the console.** Refused by phase 25 (a file the service could write would let a database superuser put code into the reader).
- **The operator creates sources from Kubernetes Secrets.** It would put every source password in the operator's reach and against K-g (the operator manages the cluster only).
- **A default-deny egress policy.** It would break DNS, peers, anchors and backups for every user to protect one feature.

## Notes of the build: the control plane (agent k60cp, 2026-12-22)

- **The report of the sidecar is a file, not a frame (a deviation from the design, section 14 item 2).** The launcher starts one JVM per connection, so a "ready frame" per report would cost a JVM start. The launcher writes `/run/kingres-cdc/report.json` (schema 1: version, protocol, runtime, drivers with digests, `maxRunners`, memory limit and free memory, runners, time) every 30 seconds into the shared `emptyDir`; `kingresd` reads it (`internal/hostfacts/cdcsidecar.go`) and counts a report older than 120 seconds as an absent runner. It is the only way `kingresd` learns the driver digests, because the drivers are not mounted in its container. Sidecar mode is `orchestrator=kubernetes` with `KINGRES_CDC_SOCKET` set.
- **Base defects (section 2, F1 to F3), checked against int060.** F1: 0.5.x refuses every mirror under `orchestrator=kubernetes` (`Runtime.RequireHost`); 0.6.0 refuses only a Debezium kind without the sidecar, and never a PostgreSQL source. F2 was fixed in 0.5.x (the capability gate reads the record of the CDC package). F3: `ServersFn` was wired in 0.5.x; `runner_memory_unavailable` is raised from 0.6.0.
- **Cluster-unique names (decision 8)** are chosen when the mirror is created (`internal/cdcnaming`) and stored in its row (migration 0063: `name_tag`, `replica_id`; NULL = the old names). A creation while the cluster id is unknown is refused (503, retryable); a later change of the cluster id changes nothing.
- **The capacity of the sidecar (decision 9)** (`maxRunners`) is counted over the running mirrors of a Debezium kind only; `cdc.maxMirrors` counts every mirror.
- **Not built here:** the launcher (`-no-drop`, `-version`, `report.json` writer), the runner image, the chart and operator parts, the Kubernetes guide pages and the kind trials belong to agent k60k8s. The tests of the control plane ran without a cluster: unit tests of the report reader, the gate, the refusals, the naming and the configuration; the migration on a real PostgreSQL (WSL).
- **A lost schema history (round 2 review).** The runner decides the snapshot mode at each start: `recovery` only with a committed token and a missing or empty history file, else a plain resume; `kingresd` always sends `initial`. Debezium warns that after a lost history a DDL during the outage can be decoded with the new structure; rule C8 blocks the changed table until a re-copy. MySQL and MariaDB are at risk, Oracle with or without history (online catalog), SQL Server and Db2 low. **Future work: a durable history.** The runner's schema-history records would be handed to `kingresd` in CCE frames, stored bounded with the mirror (not as a JDBC history in the system database), and returned in the Start frame so that the runner can restore the file before the connector starts. Not built in 0.6.0.
