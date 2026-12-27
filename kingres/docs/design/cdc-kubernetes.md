<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Change data capture on Kubernetes: design for release 0.6.0

Build notes (2026-12-22, agent k60cp): the control-plane side is built; the sidecar reports through a file `report.json` and not a frame (deviation from section 14 item 2, recorded in [ADR 0086](../adr/0086-the-change-data-capture-runner-runs-as-a-sidecar-container-of-every-server-pod.md), "Notes of the build"); of the base defects F1 to F3 only the missing `runner_memory_unavailable` and the blanket refusal on Kubernetes were still open on int060.

Status (2026-12-26): **decided and built in 0.6.0** (runner image, chart, operator, kind trials; see ADR 0086, notes of the build). The earlier status line follows: designed and decided on 2026-12-22. On 2026-12-22 the owner accepted every recommendation of section 17 (questions 1 to 14), so each recommendation below is a decision; the decision record is ADR 0086. The text of 2026-12-18 follows: **designed, not built, not decided.** Written for release 0.6.0 by the agent `k8scdc`. Nothing in this document is an owner decision yet; the open questions are in section 17 and the draft decision record is [ADR 0086](../adr/0086-the-change-data-capture-runner-runs-as-a-sidecar-container-of-every-server-pod.md) (status Proposed).

It extends [cdc-phase25.md](cdc-phase25.md) (phase 25, released in 0.5.0, in particular sections 8, 13 and 22, which say that Kubernetes is not available) to the Helm chart and the operator of phase 21 ([kubernetes-phase21.md](kubernetes-phase21.md), [kubernetes-upgrade-image-run.md](kubernetes-upgrade-image-run.md), [ADR 0053](../adr/0053-kingresdb-on-kubernetes-is-a-helm-chart-and-an-operator-that-leave-failover-to-kingresd.md), [ADR 0075](../adr/0075-the-operator-upgrades-a-kubernetes-cluster-by-replacing-pods-in-the-order-of-an-image-run-of-kingresd.md)). It changes no rule of phase 25 (the owner decisions D1 to D4 and P25-1 to P25-19 stand), it changes no PostgreSQL code and no extension, and it keeps the complete row-moving distributed scan as the fallback for every query. Everything marked **[Needs verification]** was not settled by reading the repository and names the trial that settles it (section 15). "Paths" are below `kingres/` unless they begin with `src/` or `contrib/`.

## 1. Goals and non-goals

**Goals.**

1. A cluster made by the chart or the operator can run a mirror of every source kind of phase 25 (PostgreSQL, MySQL, MariaDB, SQL Server, Oracle, Db2) with the same behaviour as on a host: same protocol, same applier, same guard, same cutover, same alerts.
2. The runner (a JVM with Debezium and a JDBC driver, holding the source's credentials in memory) is **isolated from the database server at least as strongly as on a host**, and the pod keeps the security context of phase 21 (non-root, no capability, read-only root file system).
3. Administrator-supplied JDBC drivers (Oracle, Db2, MySQL) reach the runner without an upload path through the console and are checked by SHA-256 as today.
4. Source credentials never appear in the custom resource, in a ConfigMap, in an environment variable or in a Helm value.
5. The operator stays what ADR 0053 made it: it builds the pod, it does not run mirrors, it never restarts a server for a reason other than a phase 19 image run (K4, K8), and it has no rollback.
6. The chart (without the operator) and the operator build the same pod (rule K12).
7. A test plan that runs on kind and does not need the project's whole matrix to be rerun for every change (owner rule of 2026-12-12).

**Non-goals.**

- No change of the owner decisions of phase 25; no new source kind; no Kubernetes-only behaviour of the applier.
- No in-place move of a running mirror from a host cluster to a Kubernetes cluster (section 13 says why and gives the path that works).
- No operator that creates sources or mirrors, and no source password in any Kubernetes object (section 5).
- No egress gateway, NAT or service mesh of the project's own: the source must be able to admit the cluster's egress address, and making that address stable is the user's infrastructure (section 9).
- No ARM image: the server image is amd64 (K-f of phase 21), and so is the runner image.
- No change to live transfer (phase 24), which stays refused on Kubernetes (`internal/livetransfer/outpreflight.go:206`).

## 2. Facts checked

Every row names where it was read. Where a fact comes from the phase 25 design text and was not re-read in code, the row says so.

| # | Statement | Source |
|---|---|---|
| F1 | The guide and the design say Kubernetes is not supported for mirrors, and the design says the answer is 422 `not_available_in_container`. **In the code as read there is no such refusal for change data capture**: the only user of the container refusal is the outgoing live transfer. No package under `internal/cdc*` or `internal/httpapi/handlers_cdc.go` tests the orchestrator. So today the refusal on Kubernetes is only de facto (F2, F3), and a native PostgreSQL mirror is not refused at all by code. The documented answer is **not implemented** | `docs/guide/change-data-capture.md:188`; `docs/design/cdc-phase25.md` section 22, row "Kubernetes"; `docs/architecture.md` (phase 25 item 10); `internal/livetransfer/outpreflight.go:34, 206`; grep of `Orchestrator` over `internal/` and `cmd/` (users: config, upgrade, peer refresh, live transfer wiring) |
| F2 | The capability gate of a Debezium mirror asks the package list of every server for `kingres-cdc` (or `kingres-pg<N>-cdc`); the list is read from `share/packages/<name>.json`, **and the reader only accepts the names `plpython`, `plperl` and `jit`**; no file of the CDC package writes `share/packages/kingres-cdc.json`. As read, the gate can never see the package, on a host or in the image. **Not run; the main session should check on a package install** (it would mean a mirror of a Debezium kind is refused with `package_missing` on a host that has the package) | `internal/ops/cdc_capability.go:13-40`; `internal/hostfacts/hostfacts.go` (`packageNames`, `Packages`); `internal/api/packages.go:11-13`; no match for `kingres-cdc.json` in `packaging/` |
| F3 | The per-server report of the runner (`GET /cdc/servers`, `CdcServer`: package version, runtime, drivers, socket, runners, free memory) is declared and served, but **`Runtime.ServersFn` is never set outside tests**, so the operation answers 503 `runner_unavailable`. The problem code `runner_memory_unavailable` is declared and **never raised**, so the "free memory" check of phase 25 section 13 does not exist | `internal/cdcruntime/runtime.go:329, 383-388`; `internal/httpapi/handlers_cdc.go:1046`; `internal/problem/problem.go:273, 646`; grep of `ServersFn`, `RunnerMemoryUnavailable` |
| F4 | `kingresd` starts a runner by connecting to a Unix socket (`/run/kingres-cdc/runner.sock`, override `KINGRES_CDC_SOCKET`) and stops it by closing the connection. The source's password is put in the properties and goes to the runner's memory only | `cmd/kingresd/cdc_debezium.go:26-47, 55-58` |
| F5 | The socket on a host is made by systemd (`root:kingres`, 0660) and starts one JVM per connection as the user `kingres-cdc`. The unit denies loopback, link-local, multicast and `0.0.0.0/8` addresses to the runner (`IPAddressDeny`), opens only `127.0.0.53`, and has `MemoryMax`, `TasksMax` and `InaccessiblePaths=/var/lib/kingres /etc/kingres /run/kingres` | `packaging/cdc/kingres-cdc@.service:22, 52-56` and the phase 25 design section 13 |
| F6 | The image variant `kingres:<version>-pg<N>-cdc` is the plain image plus `/opt/kingres-cdc` and a root launcher. Its entrypoint **starts as root**, starts `kingres-cdc-launcher`, then drops to the user `kingres` with `setpriv`; it exits when root lacks `CAP_SETUID` or `CAP_SETGID`, and when started with `--user` it runs the plain entrypoint and offers no runner. `Dockerfile.cdc` has `USER root` and `ENTRYPOINT tini -- kingres-cdc-entrypoint` | `packaging/docker/Dockerfile.cdc`; `packaging/cdc/cdc-entrypoint`; `packaging/cdc/launcher/main.go` |
| F7 | The launcher listens on the socket (`root:kingres` 0660), forks a child per connection that drops to `kingres-cdc` (`setpriv`, no new privileges, empty capability sets, `prlimit`), sets `STATE_DIRECTORY=/var/lib/kingres-cdc/state` and `KINGRES_CDC_PEER_USER=kingres`, and refuses more than `-max-runners` (default 32) children. A flag `-test-no-drop` skips the drop (for tests only) | `packaging/cdc/launcher/main.go:28-112` |
| F8 | The runner checks that its peer is the user named in `KINGRES_CDC_PEER_USER`; its launcher script runs `/opt/kingres-cdc/jre/bin/java` with `-Xmx<HEAP_MB>m` (128 to 1024), puts the three driver directories on the class path, and reads `/etc/kingres/cdc-runner.conf` | `cdc/runner/src/main/java/org/kingres/cdc/runner/Runner.java:392`; `packaging/cdc/kingres-cdc-runner`; `packaging/cdc/cdc-runner.conf` |
| F9 | The drivers of Oracle, Db2 and MySQL are added by root with `kingres-cdc-driver add --kind K FILE --sha256 HEX`, which checks that the file is a ZIP, never loads it, copies it to a root-owned directory and records name, size, SHA-256 and version in `drivers.manifest`. A mirror records the digest it started with, and a server with another digest is refused until `confirmCdcDriver` | `packaging/cdc/kingres-cdc-driver`; `internal/httpapi/handlers_cdc.go` (`confirmCdcDriver`); `docs/guide/change-data-capture.md:19-26` |
| F10 | The pod of phase 21 runs `RunAsNonRoot` as 10001:10001, `fsGroup` 10001, `readOnlyRootFilesystem`, `allowPrivilegeEscalation: false`, capabilities dropped (`ALL`), seccomp `RuntimeDefault`, no service account token, no service links, no host namespaces. It has one regular container (`kingresd`) and one init container; volumes: the data claim, `tmp`, `dshm`, the REST TLS Secret, the formation Secret. `shareProcessNamespace` is not set | `operator/internal/builder/statefulset.go:100-205, 241-310` |
| F11 | `spec.image.variant` is `plain` or `full`, immutable; the tag is `<version>-pg<major>[-full]`; one optional digest. The update approval carries **one** `imageDigest`; the operator checks `templateHasImage` over all containers; the image check pod runs `kingresd -version` from one image | `operator/api/v1alpha1/kingrescluster_types.go:84-104, 380-405`; `operator/internal/builder/imagecheck.go:19-75`; `operator/internal/controller/update.go:59, 131-134, 333-340` |
| F12 | A change of the resource that needs a restart is **staged** (`RestartRequired`) and the person restarts the pods; the operator deletes a pod only for a scale-down after a drain and for an image run, in the order the run's `awaitingServer` names. There is **no rollback**: the way back is the backup or roll-forward | `docs/design/kubernetes-phase21.md` K4, K8; `docs/design/kubernetes-upgrade-image-run.md:186, 315`; `docs/guide/kubernetes.md:74, 124` |
| F13 | The chart's NetworkPolicy has ingress rules only; there is no egress policy unless `networkPolicy.egress` is set (free-form rules). A restore of a cluster is not available in a container | `deploy/helm/kingres-cluster/templates/networkpolicy.yaml`; `docs/guide/kubernetes.md:124` |
| F14 | The root key of the credential store defaults to `store.key` in the store directory (the data volume). An external key file is the setting `secrets-key-file`, which is **config-file only** (`fileOnly: true`); neither the chart nor the operator mentions it | `internal/config/config.go:163-166, 306`; `docs/design/credential-store-040.md:103, 343-370`; grep of `deploy/helm` and `operator/` |
| F15 | A Debezium mirror's replica id for MySQL and MariaDB is `4_000_000_000 + mirrorId`, and a PostgreSQL slot is `kingres_cdc_<mirrorId>`; both numbers are per cluster, so two clusters that mirror one source can choose the same id | `cmd/kingresd/cdc_debezium.go:51-53, 70`; `internal/cdcnative/slot.go:15` |
| F16 | `cdc.maxMirrors` defaults to 4 (1 to 16); a mirror over the limit waits. The alert `cdcConnectionHint` (info) says a server was added after a mirror started and the source's firewall must admit its address | `internal/cdcsettings/settings.go:64`; `internal/cdckeeper/alerts.go:32, 190`; `docs/guide/change-data-capture.md:183` |
| F17 | On Kubernetes `kingresd` re-resolves the trusted peers every 5 s (K21-C3) and a pod's address changes at every recreation; the manager leader follows the primary of the map group, so it can be on any server | `docs/design/kubernetes-phase21.md` K3; `internal/config/config.go:364-366`; ADR 0018 |

## 3. Where the runner runs: the choice

The runner today is "one JVM per mirror, started by connecting to a socket on the leader's own server" (F4). The question is what plays the part of the socket unit on Kubernetes.

| | Chosen: **a sidecar container in every server pod** | A: the `-cdc` image variant as the server container | B: a separate Deployment (a runner service) | C: a Job or pod per mirror made by the operator |
|---|---|---|---|---|
| Idea | A second container (`cdc-runner`) in each pod, its own slim image, listening on a socket in a shared `emptyDir`; `kingresd` connects as today | The pod's only container is `kingres:<v>-pgN-cdc`, whose root entrypoint starts the root launcher (F6) | A Deployment with its own Service; `kingresd` of the leader connects over the network | The operator creates a pod when a mirror starts and deletes it when it stops |
| Protocol change | None (same socket, same frames) | None | **New transport**: TCP with mutual TLS and authentication, because the runner today refuses TCP by design (phase 25 section 8) and the credentials would cross the network | None, but the pod must reach the leader |
| Privilege | None: the container runs as its own non-root user, with the pod's security context | **Root entrypoint and the capabilities `CAP_SETUID`/`CAP_SETGID`**: contradicts F10 (`RunAsNonRoot`, drop `ALL`); the entrypoint refuses to start without them (F6) | None | The operator needs `pods/create` and sits on the path of every mirror start (K7: the operator is not on any path of data) |
| Isolation of the JVM from PostgreSQL | **Stronger than on a host**: another container, the data volume is not mounted in it, `shareProcessNamespace` stays off. Weaker in one thing: same network namespace (section 9) | Weaker than a host: same container, only file permissions (F6) | Strongest (another pod, own network policy) | Strong |
| Memory | Own container limit, so the JVM cannot push `kingresd` into its cgroup limit (K21-C2 reads the limit of its own container) | Shared limit: a runner's heap competes with PostgreSQL's quota | Own | Own |
| Leader moves | The leader's own pod already has the sidecar; nothing to do | Same | The Service must reach whichever pod hosts the leader; the leader must authenticate to the runner service and the other way | The operator must notice a leader change and move the pod |
| Egress identity (the source's firewall) | Pod address of the leader; changes at every recreation and leader move | Same | **One workload with one address set**, easy to give a network policy and a fixed egress | One pod address per mirror |
| Cost | A few MB idle per pod; a new image; template change | The image is bigger for every pod (JRE), and the chart's `variant` enum and tag grammar change | A new component, a new protocol, new secrets, new failure modes | New operator verbs and a controller loop |
| Verdict | **Chosen** | Rejected: needs root in the pod, and the JRE in every server image | Rejected for 0.6.0: it is the right shape only if the egress identity matters more than the protocol and the security cost; kept as the answer to open question 1 | Rejected: breaks K7 and K1 |

**Why the sidecar is better than the host in one respect and worse in another, said plainly.** On a host the runner's file system is limited by systemd to one state directory and the service's data is `InaccessiblePaths` (F5). In the sidecar the data volume simply is not there: `/var/lib/kingres` is not mounted into the container, so the sealed credentials of other sources, the keys of the store and the PostgreSQL data cannot be read even by a compromised JVM. What the sidecar loses is the **kernel address filter**: containers of a pod share one network namespace, so the runner can open `127.0.0.1:8091` (the REST port of `kingresd`), `127.0.0.1:5432` and the instance ports 6432 to 6531, which `IPAddressDeny` kept it from on a host (F5). Authentication still stands on all of them (REST token, PostgreSQL password and `pg_hba`, mutual TLS on the internal port), but **the brake is gone and the guide must say so** (risk R3, section 16). **[Needs verification]** trial K-T8 checks what a process of the sidecar can reach on loopback.

### The sidecar, in detail

- **Container `cdc-runner`** in the pod template of every server (both the operator's builder and the chart's StatefulSet), present only when `cdc.enabled` is on. It runs the launcher in a new **non-dropping mode**: the container already runs as its own user, so the launcher does not `setpriv`; the flag exists today as `-test-no-drop` (F7) and becomes a supported mode named `-no-drop` (a code change of the launcher, section 14). The launcher listens on `/run/kingres-cdc/runner.sock` inside a shared volume.
- **Security context** of the container: `runAsNonRoot`, user and group 10002 (not 10001, so the runner is not the user of `kingresd`), `readOnlyRootFilesystem`, `allowPrivilegeEscalation: false`, capabilities dropped (`ALL`), seccomp `RuntimeDefault`, no token (the pod already has `automountServiceAccountToken: false`). `shareProcessNamespace` is not set. This is the same context as F10 with another user, so the chart's and the operator's security tests apply unchanged.
- **Volumes.** `cdc-run`: an `emptyDir` (memory-backed, 1 Mi) mounted at `/run/kingres-cdc` in the sidecar (read-write) and in `kingresd` (read-write, because connecting to a socket needs write permission on the socket file). The pod's `fsGroup` 10001 gives the socket the group 10001, so `kingresd` (user 10001, group 10001) may connect and 10002 may not be confused with it; the mode 0660 is as on a host. `cdc-state`: an `emptyDir` (size limit, default 512 Mi) for the schema-history cache and the JVM's temporary directory (`-Djava.io.tmpdir`); it is a cache by design (phase 25 section 8: lost history means the recovery mode and the structure compare), so no claim is needed, and a leader change loses it on a host too. `cdc-drivers`: section 4.
- **Environment.** `KINGRES_CDC_SOCKET=/run/kingres-cdc/runner.sock` is set on `kingresd`; `KINGRES_CDC_PEER_USER=kingres` on the sidecar (F7, F8). The runner image has an `/etc/passwd` entry named `kingres` with uid 10001 so that the peer check by name works. **[Needs verification]** K-T2 (the peer check with the credentials of a connection from another container).
- **No impact on readiness.** The sidecar has no readiness probe that the pod waits on, and the launcher is a small Go process that stays up when a JVM child dies, so a failing runner never makes the pod `NotReady` and never removes a server from the Services. The failure that remains is the container being killed (an out-of-memory kill of the whole container, or a crash of the launcher); then a container restart of the sidecar alone does not restart `kingresd`, but a pod that shows a restarting container can be marked not ready by the kubelet while the container is not running. **Result (K-T6, ADR 0086 notes): the sidecar is a regular container; one out-of-memory kill takes the whole container and the pod stays Ready, repeated ones can give CrashLoopBackOff.** The trial question was: K-T6 (kill the sidecar, kill a JVM, exceed the sidecar's memory limit, with `kingresd` under write load: the pod's readiness and the Services) decides whether the sidecar is a regular container or a native sidecar (`initContainers` with `restartPolicy: Always`, available in every Kubernetes version the project supports, K-d).
- **The runner image** is new and slim, because the plain server image carries no JRE and the `-cdc` variant carries PostgreSQL: **`kingres/cdc-runner:<version>`** (open question 2 asks about the name and a `-pg<N>` suffix), built from the same staging as the `-cdc` variant (`packaging/cdc/build-cdc-image.sh` already extracts the package root with `dpkg-deb -x`), with `/opt/kingres-cdc` (the runner jars of the lock file, the bundled JRE, the launcher script, the Go launcher, the notices and SBOM), the user entries above, and a minimal base with `tini`. It is amd64 only (K-f). It carries no PostgreSQL, no `kingresd`, no shell tools beyond what the launcher script needs. Its image digest is pinned like the server's (section 8).
- **Memory and the number of runners.** The container limit is `cdc.runner.resources.memory`; every running mirror is one JVM with `heapMB` (default 512) plus about 512 MiB of runtime and driver memory (the unit's own sizing, phase 25 section 13). The chart and the operator **refuse to render** a limit below `maxRunners x (heapMB + 512) + 128 MiB`, with defaults `maxRunners` 2, `heapMB` 512, so **2176 MiB**. The launcher's `-max-runners` is set from `maxRunners` (today's default 32 is for hosts, F7). Because `cdc.maxMirrors` is a runtime setting with the default 4 (F16) that the chart cannot see, `kingresd` must clamp its own limit to the capability report of the sidecar (`maxRunners`, section 14); with the default of 4 on a pod sized for 2, the third mirror waits as the guide already says for a mirror over the limit.

## 4. JDBC drivers on Kubernetes

The rule of phase 25 does not change: **no upload through the console or REST**, because a file the service could write would let a database superuser of the cluster put code into the reader, which holds the source's password (guide, "What you install"). On a host the driver directory is root-owned and read-only to the service. In a pod the equivalent is: **the sidecar mounts the drivers read-only, nothing the service writes can reach them, and the digest is recorded and compared as today** (F9).

| Option | How | For | Against |
|---|---|---|---|
| **a. A derived runner image (the primary way)** | The user builds `FROM kingres/cdc-runner:<version>` and runs `kingres-cdc-driver add --kind oracle ojdbc11.jar --sha256 <vendor checksum>` in a `RUN` step (the script is in the image and needs no root where the image build runs as root); pushes it to a registry of their own; names it in `cdc.runner.image` (and a digest) | Immutable; the same digest on every pod by construction; nothing fetched at run time; works air-gapped; the manifest and digest check are the script's own | The user needs a registry and a rebuild at every release (the guide gives a four-line Dockerfile and a note that the base image must be the release's) |
| **b. An init container that downloads** | `cdc.drivers: [{kind, url, sha256, authSecret}]`; an init container of the runner image (non-root) downloads each file into the `cdc-drivers` emptyDir, **refuses a SHA-256 that differs from the one in the resource**, and writes the manifest with the same script logic; the sidecar mounts the volume read-only | No registry needed; the checksum is in the resource, so a changed file is a visible diff and a refusal | The pod start needs egress to the vendor or a mirror; a pod that cannot download does not start (a fail-closed choice that must be said); the vendor URL and its licence terms are the user's; credentials for a private mirror come from a Secret (never the resource) |
| c. A claim filled by a Job | An existing claim mounted read-only into the sidecar | Works for big or unusual drivers | A claim shared by pods (ReadOnlyMany) or one per pod; a second thing to keep equal; an extra Job to fill it. **Not in 0.6.0** (kept in section 17) |
| d. A Secret or ConfigMap | The jar as a Kubernetes object | Simplest | **Impossible**: an object is limited to about 1 MiB and the drivers are several MiB (**[Needs verification]** sizes of the jars of the trials: `ojdbc11` 23.5.0, `jcc` 11.5.9.0) |

**Recommendation:** ship **a** and **b** in 0.6.0; leave **c** out. The SQL Server and MariaDB drivers are in the image already (guide), MySQL's is user-supplied until the legal check (decision P25-3), so a cluster that mirrors only those kinds needs neither.

**The digest check on Kubernetes.** Every pod of one cluster gets the same image and the same `cdc.drivers`, so the digests agree by construction, and the existing mechanism applies unchanged: the runner reports the digest of the driver it loads in its `Start` handshake, the mirror records the first digest (`driver_digest`), and a server that reports another is refused with 409 `driver_changed` until an administrator confirms it (`confirmCdcDriver`). What is new is the **operator's own check**: a change of `cdc.runner.image` or `cdc.drivers` changes the pod template, which is a staged change (section 8), and the status shows, per server, the digests the sidecar reports (section 7). **Limit:** the per-server report that carries these digests is declared but not served (F3), so the report must be built first (section 14).

## 5. Secrets

1. **Source credentials do not go through Kubernetes.** A source is a record made by an administrator in the console, REST or `kingres-cli` (`createCdcSource`, write-only `password`, `clientKey`, `clientCertificate`, `rootCertificate`); the password is sealed in the cluster's credential store (a directory on the data volume, replicated between servers by the internal API) and goes to the runner's memory in the `Start` frame (F4). This is unchanged on Kubernetes and **nothing about a source is in the custom resource, a ConfigMap, an environment variable or a Helm value.** The operator holds no source password and creates no source (K-g: the operator manages the cluster only; databases and roles stay with the console and the CLI).
2. **The root key of the credential store should be a Kubernetes Secret, not a file on the data volume.** By default the key sits beside the sealed files (`store.key`, F14), so a copy of the claim (a volume snapshot, a backup of the claim, a node's disk) carries both. The setting `secrets-key-file` exists for exactly this ("a Kubernetes Secret" is named in the credential store design, `credential-store-040.md:345`), but it is **config-file only** (F14) and nothing in the chart or the operator sets it. This design adds an optional `secrets.keySecret` (name of a Secret holding `key`, mounted read-only at a fixed path in `kingresd` only, mode 0400) and the environment or config-file wiring that sets `secrets-key-file` to it. The sidecar never mounts it. A missing Secret makes the secrets unreadable and tasks pause with `credential_missing` (the store's own rule, no regeneration). With `secrets.keySecret` unset the behaviour is today's, and the guide says what that means for a snapshot of the claim. Whether this is in scope for 0.6.0 or a later release is open question 6.
3. **The Secrets the sidecar path itself uses** are only: the pull secret of the runner image (the cluster's existing `image.pullSecrets`, applied to the pod), the optional download credential of a driver (`cdc.drivers[].authSecret`, mounted into the init container only), and, where a mirror's source needs a client certificate, nothing: those are stored with the source (item 1), not in a Secret.
4. **What the sidecar sees.** Its environment has no secret. The `Start` frame carries the credentials in memory; the runner writes nothing of them to its state directory (phase 25, C12 and C13). Nothing in the pod template names a source.

## 6. Interplay with failover, restarts and scale

| Event | What happens, on Kubernetes |
|---|---|
| Failover of a shard group | Unchanged (phase 25 section 22): the applier repeats on `KS001`; no runner is involved |
| Manager leader change, restart of `kingresd` or of its pod | The keeper of the new leader starts the runner **on its own pod's sidecar** from the committed position (phase 25 section 22); the old runner ends when its connection closes or after 60 s without a frame. The source sees a **new client address** (F17); section 9 |
| Pod deleted, node lost | The sidecar dies with the pod. If it was the leader's, the mirror resumes on the new leader; if not, nothing happens. The runner's history cache in the emptyDir is lost, which is the same as a leader change on a host (recovery mode and the structure compare) |
| The sidecar alone is restarted | The JVMs end, `kingresd` sees the connections close and the keeper restarts the runners from the committed position with the backoff and `cdc.runnerMaxRestarts` of phase 25; no mirror is re-snapshotted |
| Scale up | The new pod has the sidecar from the template. The source's firewall must admit the new address (the info alert `cdcConnectionHint` exists, F16). The pod joins as any server; the leader may later move to it |
| Scale down (drain) | `drainServer` first, as K4 says. A drain of the server that holds the leader moves the leader; mirrors resume as above |
| Rebalance, bucket move, failover during a cutover | Unchanged (phase 25 section 22, rows C14 and C20): not excluded either way |
| The package set rule (ADR 0045) | On Kubernetes the set is the image pair of one pod, so there is no mixed set inside a pod; across pods a mixed state exists during an image run (section 8) |

**Why the runner is not pinned to one pod.** The leader follows the map group's primary (ADR 0018); pinning the runner would need a leader pin, which is a product decision outside this design. Every pod therefore carries the sidecar, and it costs a few megabytes while idle (the launcher only; a JVM exists only for a running mirror).

## 7. The custom resource, the chart values, validation and status

All additions are **additive and optional** to `v1alpha1` (design 15.4: a change that is not additive would need a new version, and this is not). Defaults keep today's behaviour: with `cdc.enabled` false the pod template is byte-identical to the template of 0.5.2 (a golden test, K12).

```yaml
spec:
  cdc:
    enabled: false                 # adds the sidecar and its volumes; off by default
    runner:
      image: ""                    # default kingres/cdc-runner (same registry rule as image.repository)
      digest: ""                   # sha256:..., required when enabled and for an update (same rule as image.digest)
      heapMB: 512                  # 128..1024, as the launcher accepts (F8)
      maxRunners: 2                # 1..16, the most JVMs at once in this pod
      resources:
        memory: ""                 # default and floor: maxRunners x (heapMB + 512Mi) + 128Mi
        cpu: "500m"                # request; no limit by default (a limit throttles a JVM)
      stateSize: 512Mi             # emptyDir size limit of the cache
    drivers:                       # option b of section 4; empty when the image already carries them
      - kind: oracle               # oracle | db2 | mysql
        url: https://...           # https only
        sha256: "<64 hex>"         # required, checked by the init container
        authSecret: ""             # optional: Secret with username and password for a private mirror
    egress:
      restrict: false              # section 9; false changes nothing
      allow: []                    # [{cidr: 10.20.0.0/24, ports: [1521]}]
  secrets:
    keySecret: ""                  # section 5, item 2
```

**Validation** (CRD CEL and the chart's `values.schema.json` and `validate.yaml`, both, K12):

- `cdc.enabled` requires `cdc.runner.digest` (a tag alone is refused, as for `image.digest`), a version equal to `spec.version`, and `image.variant` of `plain` or `full` (the variant `-cdc` is never used on Kubernetes).
- `heapMB` 128 to 1024; `maxRunners` 1 to 16; memory not below the floor; `stateSize` not below 256 Mi.
- `drivers[].url` must be `https`, `sha256` is 64 hex characters, `kind` is one of the three, at most one entry per kind and file name, at most 6 entries.
- `egress.allow[].cidr` is never `0.0.0.0/0` or `::/0` and no wider than /8 (IPv4) or /32 (IPv6), the same bounds as `trustedProxyRanges`, so that "restrict" cannot be written as "allow everything".
- `cdc.enabled` is **not immutable** (it can be switched on later), but a change of it, of `runner.image`, `heapMB`, `maxRunners`, `resources`, `drivers` or `secrets.keySecret` changes the pod template and is **staged**, not carried out (section 8).

**Status** (read from `kingresd` by the operator with read-only operations; it needs `listCdcServers` and `listCdcMirrors` added to its closed table of operations, and both are served at the `kingres_ops` role, `internal/contract/operations_gen.go:89`):

```yaml
status:
  cdc:
    enabled: true
    runnerImageDigest: sha256:...
    servers:
      - name: db-0
        runner: Ready            # Ready | Absent | Incompatible | Unreachable
        protocol: 1
        drivers: [{kind: oracle, file: ojdbc11.jar, digest: "..."}]
        runners: 1
    mirrors: {active: 2, paused: 0}
  conditions:
    - type: CdcRunnerReady       # every server's sidecar reports ready
    - type: CdcDriversDiffer     # two servers report different driver digests
    - type: CdcImageMismatch     # the sidecar's version is not the server's (during a run: expected)
```

The conditions are information only: they block nothing and never restart anything (K8). A cluster with active mirrors and `cdc.enabled: false` in the resource gets a warning condition `CdcSidecarMissing` (a mirror needs a server without the sidecar to be leader).

**The product's own switch stays the administrator's.** `cdc.enabled` of the resource only shapes the pod. The setting `cdc.enabled` of the product (phase 25 rule C1, "off means off") is switched in the console or REST by an administrator, never by the chart or the operator.

## 8. Rolling upgrade of the operator and of the images; no rollback

1. **Two images, one version.** An update that targets version V needs the server image digest and the runner image digest. `spec.update.approve` gets **`runnerImageDigest`**, required when `cdc.enabled` is on; an approval without it is refused like an approval without `imageDigest` (T35 of phase 21). The operator patches the template to both digests at the same moment, so a pod never has a sidecar of another version than its server. The run's own checks stay `kingresd`'s.
2. **The "has the image" check covers both containers.** `templateHasImage` (F11) becomes "every container that must change has its new image". **[Needs verification]** that the run's `awaitingServer` guard and the template release (update.go:257-259) do not release one image before the other.
3. **The image check on nodes.** `update.imageCheck: Pod` runs one pod per node with one container of the target image, running `kingresd -version`, and the chart's admission policy allows exactly that shape (F11). It gets a second kind of pod for the runner image (command `kingres-cdc-launcher -version`, a flag that exists for this purpose and is added), under the same policy with a second allowed command. The `Manual` default prints both commands in the guide.
4. **Mirrors across an upgrade.** The operator deletes the manager leader's server last (phase 19's order, ADR 0075). A pod that hosts the leader takes its sidecar with it; the keeper resumes on the new leader on the new image. A runner of the new version meeting a leader of the old version cannot happen inside one pod, but **can happen across pods**: the new leader's `kingresd` and its own sidecar are the same version, so the `Hello` protocol check of phase 25 section 13 is satisfied; the mixed state `mixed` of phase 19 stays as it is, and phase 19's preflight is already asked to name an active mirror as a warning. **A mirror never blocks an upgrade** (C14), and the source's retention is the clock during the run (the guide already says so for hosts).
5. **No rollback.** Neither the operator nor the chart changes the runner image back. A runner image that does not start leaves the sidecar `ImagePullBackOff` or crash-looping; because the sidecar does not decide readiness (section 3), the run's `Wait for <server>` is not held by it, **but the mirrors that need a runner on that pod are stopped** and say `runner_unavailable`. The exit is **roll-forward**: fix the image and approve the same target again (ADR 0075, item "no operator rollback"). The guide gives the order for a cluster with active mirrors: check the runner image on the nodes first (`imageCheck: Pod` covers it).
6. **Enabling or disabling the sidecar on an existing cluster is staged.** The template changes; nothing restarts (K8). The condition says `RestartRequired` and the guide gives the manual procedure (one server at a time, the manager leader last). The operator **refuses to stage `cdc.enabled: false` while the product reports active mirrors** (the operator reads `listCdcMirrors`; this is a refusal of its own cheap kind, like "no downgrade"), because the pods would lose the runner under a running mirror. The resource can still be forced by removing the mirrors first.
7. **The operator's own upgrade** (design 15.4): `helm upgrade` of the operator replaces its Deployment only and leaves the pods alone. A new operator reading a cluster with `spec.cdc` it does not know would ignore the field; the skew rule (the operator manages its own version and the previous release) means an operator of 0.5.x never sees `spec.cdc`, because the CRD of 0.6.0 is installed first (the CRD is applied by the person, `kubectl apply --server-side`). The first release that has the sidecar therefore needs the **CRD upgraded before the operator** and the guide says so.
8. **The first upgrade into a version that has the sidecar is manual for the sidecar** (the same statement ADR 0075 makes for the image run: the run is a kind of the running version): a cluster at 0.5.x has no sidecar, so the person edits the resource and restarts the pods once.

## 9. The network: egress to sources, NetworkPolicy and the source's firewall

1. **The source sees the pod's address, and it changes.** The runner connects from the leader's pod (F17). The source's firewall cannot name a pod address that changes at every recreation, and it changes more often than on a host. Phase 24 gave this as its reason for refusing Kubernetes, and it stays true for the runner. What 0.6.0 provides is **documentation and a check, not a fix**: the guide names the ways the user can give the cluster a stable egress address (a NAT gateway of the cloud or the data centre, the egress gateway of the CNI, a dedicated node pool with a fixed address and `scheduling.nodeSelector`), and the preflight of a Kubernetes cluster adds a **note** `egress_address_not_stable` (an information item, never a blocker) that names the address the source will see (read by the runner's own connection test where the kind allows) and says how many servers can be the leader. The alert `cdcConnectionHint` already says a server was added.
2. **Default policy: unchanged.** The chart's NetworkPolicy has no egress section unless `networkPolicy.egress` is set (F13), so by default a pod can reach any address. This design does **not** change that default: a default-deny egress policy would break DNS, peers, anchors, backup repositories and every other outgoing feature of the cluster, and it must not be introduced by a change about mirrors.
3. **Opt-in restriction.** With `cdc.egress.restrict: true` the chart and the operator add an egress section to the pod policy: peers on the internal ports, DNS (kube-dns on 53/UDP and TCP), the anchor and backup targets are **not** known to them, so with `restrict` the user must list every outgoing destination of the cluster in `networkPolicy.egress` and the CDC sources in `cdc.egress.allow` (CIDRs and ports). This is an opt-in because it is the user's whole egress policy in disguise; the guide says so and prints a template. The rules of `cdc.egress.allow` are merged into the same policy object (a NetworkPolicy applies to a pod, not to a container, so the sidecar and `kingresd` share the rules, F10, **[Needs verification]** K-T7).
4. **What the kernel no longer filters** (section 3): loopback and link-local reach from the sidecar. Mitigations that stay: the REST token, the PostgreSQL password and `pg_hba`, the internal port's mutual TLS, the sealed store not being mounted, and `kingresd`'s own address rule (phase 24's R3 in `internal/transferconn/guard.go:133-135, 222-223` refuses loopback, link-local and cluster addresses for what `kingresd` itself connects to; the runner's own connections are not covered by it, as on a host without the address filter). The guide says that a compromised runner can try loopback ports and that the project's check is that none of them accepts it without a credential (K-T8). A CNI that enforces a policy per container (some do, with a `hostNetwork`-free approach) is not assumed.
5. **Name resolution.** The unit opens only `127.0.0.53` on a host. In a pod the resolver is the cluster's DNS; a source named by DNS name works as for any pod, and the TLS rule is unchanged (`verify-full` needs the name in the certificate).
6. **Ingress is unchanged**: no port is opened for the runner; the socket is inside the pod.
7. **The Service Mesh annotations** of the pod (`sidecar.istio.io/inject: "false"`, `linkerd.io/inject: disabled`) stay, so a mesh does not inject its own proxy next to the runner and alter its TLS to the source.

## 10. Resources and limits

- The sidecar has its own `requests` and `limits` (section 3). Memory request equals limit (as the server's, K-c), CPU has a request and no limit by default.
- The pod's total memory is now `resources.memory + cdc.runner.resources.memory`; **the chart's and the operator's quota formula is unchanged**, because `kingresd` derives the PostgreSQL quota from its own container's limit (K21-C2) and the sidecar is another cgroup. The guide shows the new pod total for sizing and for `ResourceQuota`.
- `ephemeral-storage`: the state `emptyDir` is limited by `stateSize`; `tmp` of the sidecar is inside it.
- The JVM options are the launcher's fixed list (`-Xmx`, `-XX:+ExitOnOutOfMemoryError`, no agent, no JMX, no remote debug), set from `heapMB` through a mounted `cdc-runner.conf` from a ConfigMap generated by the chart and the operator (the file holds no secret). The existing check that rejects `-agentlib`, `-javaagent` and `-Xrunjdwp` stays in the launcher script (F8).
- The Pod's `terminationGracePeriodSeconds` (180 s) covers the sidecar: the launcher ends its children on `SIGTERM`.

## 11. Observability

- **Logs.** The runner's standard error is the container's log (`kubectl logs <pod> -c cdc-runner`), as the journal is on a host. The guide gives that command beside the console's mirror events.
- **Metrics.** The product's own series `kingres_cdc_*` (including `kingres_cdc_runner_restarts_total` and `kingres_cdc_runner_rss_bytes`, `internal/cdcnames/names.go:51-54`) are served by `kingresd` as before. The sidecar's memory and CPU are the ordinary container metrics (cAdvisor, kube-state-metrics) and the guide names the container `cdc-runner`. **[Needs verification]** whether `kingres_cdc_runner_rss_bytes` is fed on the host today; if not, it is not relied on here.
- **Alerts.** `cdcRunnerFailing`, `cdcRetentionRisk`, `cdcPackageMissing` and the others are unchanged. `cdcPackageMissing` (a server lacks the package) needs a Kubernetes meaning: **a server whose sidecar is absent or incompatible** (F2 and F3: the check it rests on has to be built first, section 14).
- **The resource** shows the status of section 7 and events for the changes the operator stages (`RestartRequired`, `CdcDisableRefused`).

## 12. Backup, restore, clone, snapshots

- The rules of phase 25 section 22 hold unchanged: a restore, a clone, a snapshot, a revert or a drop of a mirrored database is refused while the mirror is active (`KX-P25-A`), and the restore epoch is the net.
- A restore of a **cluster** is not available in a container (F13), so the cluster-restore row cannot occur on Kubernetes. Database and table restores are available and follow the rule.
- **What is in a volume snapshot of the claim:** the sealed source credentials (not the key if `secrets.keySecret` is used) and the spool files of in-flight transactions (phase 25 guide, "What a large transaction does": `liveTransfer.spoolQuotaBytes`, not encrypted, mode 0600). The guide says that a claim snapshot taken during a mirror carries both and that a restore of a claim without the key Secret leaves the credentials `unreadable` (a correct and loud outcome).
- **The runner's state** (history cache) is an `emptyDir` and is not backed up; it is rebuilt.

## 13. Migrating an existing mirror to Kubernetes

A mirror is a set of records in the system database of one cluster, an applier position in the progress table of its target database, and a position at the source (a slot, a GTID set, an SCN or an LSN). **No export or import of a mirror between clusters exists** (not found in the code as read). So an existing host-cluster mirror cannot be moved into a Kubernetes cluster in place, and the cluster itself cannot be moved either ("a rename is a new cluster", K2). The path that works, in order:

1. Create the Kubernetes cluster with `cdc.enabled` and the drivers (sections 4 and 7) and switch the product's `cdc.enabled` on. Make the source with the credentials again (item 1 of section 5; the secrets of one cluster are not exported).
2. Create a **new mirror of the same source into the Kubernetes cluster**. It takes its own initial snapshot, and the old mirror keeps running. Two things must be checked first, because a second mirror of one source from another cluster can collide with the first:
   - **The replica id of MySQL and MariaDB**: it is `4_000_000_000 + mirrorId` per cluster (F15). Two clusters whose mirrors have the same id would **disconnect each other** at the source. The preflight checks `SHOW REPLICAS` where it is visible (phase 25 section 8); the guide tells the user to give the new cluster's first mirror an id that differs, or to create and delete one dummy mirror, **[Needs verification]** that the product can be told the id; if not, the first design change below is needed.
   - **The PostgreSQL slot and publication names** are `kingres_cdc_<mirrorId>` per cluster (F15): the same collision. The preflight reports an existing slot of that name as a blocker.
3. Compare the two targets (the application's own checks, or the cutover's `checksums` read against the source), switch the application to the Kubernetes cluster, then stop the old mirror (`tables: keep` or drop) and the old cluster.

**Changes this asks of the product (small, additive):** make the replica id and the slot prefix **cluster-unique** (derive them from the cluster id as well as the mirror id) so that two clusters never collide by construction. Whether this is in 0.6.0 is open question 8. Until then the guide's manual check above is the way, and a Kubernetes cluster built for a migration should be told so.

A mirror that is already a **finished migration** (cutover done) is an ordinary table set and moves by phase 22's backup and restore or by phase 24, neither of which is a mirror concern.

## 14. What has to be built

In the order a build would go; each item is a task for a later agent, not part of this design.

1. **Base fixes, on hosts too** (section 2): make the capability gate see the CDC package (F2) or replace it by the runner's own report; serve `listCdcServers` and raise `runner_memory_unavailable` (F3); implement or remove the documented `not_available_in_container` answer (F1). **These are defects of 0.5.x, not of this design.** If confirmed, a patch release is the right place.
2. **The runner report (`CdcServer`) from the socket**: `kingresd` connects to its sidecar (or the host socket), reads the `ready` frame (kind capabilities, protocol, JRE version and digest, driver digests, `maxRunners`, free memory by the container's cgroup) and serves it at `GET /cdc/servers`; the capability gate becomes "every server reports a ready runner".
3. **The launcher**: the supported `-no-drop` mode, a `-version` flag, `maxRunners` and the cgroup memory floor, no `setpriv` or `prlimit` binary needed in the runner image; tests as the existing launcher's.
4. **The runner image** (`packaging/cdc/build-cdc-image.sh` or a sibling): slim, amd64, the user entries, the derived-image recipe for drivers; published to Docker Hub and ghcr.io with the same signed-checksum and digest rules as the server image (K-l), and added to the release's image list.
5. **Chart and operator**: the builder and the StatefulSet template (K12 golden), `values.schema.json`, `validate.yaml`, the CRD with its CEL, the status, the extended `update.approve`, the extended image check and its admission policy, the closed operation table (`listCdcServers`, `listCdcMirrors`), the `cdc-runner.conf` ConfigMap, the egress policy section, and `secrets.keySecret` with its `kingresd` wiring.
6. **`kingresd`**: the Kubernetes meaning of `cdcPackageMissing`, the clamp of `maxMirrors` to the report, the note `egress_address_not_stable`, and the cluster-unique replica id and slot prefix if open question 8 says so.
7. **`kingres-cli`** (the rule of this repository: every REST or operator change updates the CLI): `cdc servers` shows the new report fields; no new command, unless an operator command is added. The console's Mirrors page shows the sidecar state instead of the host package.
8. **Documentation**: the guide for Kubernetes, `change-data-capture.md` ("What is not done" loses Kubernetes), `limitations.md`, the wiki, the architecture item 10, and the section 22 row of the phase 25 design (replaced by a pointer to this document).

## 15. Test plan

The rule of 2026-12-12 applies: **test only what a change touches; no full gate**. The plan names the trial each claim needs, and the owner's disk and heavy-slot rules decide which engine runs when (one engine container at a time, at most three heavy jobs on the machine).

**What can run in kind.** The cluster tests of phase 21 already run chart and operator on kind (`deploy/test/chart`, `CLUSTER-TEST-PLAN.md`). A kind cluster can host the source engines as pods of a second namespace:

| Source | In kind | Notes |
|---|---|---|
| PostgreSQL 15 to 19 | yes | needs no runner; also the cheapest way to test egress |
| MySQL 8.4, MariaDB 11.4 | yes | small; the replica id collision test (K-T11) |
| SQL Server 2022 | yes | amd64, about 3 GB; the trials used a 3 GB cap |
| Oracle 23ai Free | **possible on a large machine** | about 3 GB and a large image; one engine at a time; start as the last |
| Db2 11.5 | **possible only with the extra capabilities** | the trials needed `IPC_LOCK`, `IPC_OWNER`, `SYS_NICE`, `SYS_RESOURCE` (phase 25 evidence, section on Db2); a pod that adds capabilities is refused by the restricted Pod Security level, so the source namespace needs a baseline level; it must not be in the namespace of the cluster under test |

**Trials** (names are for the build step; each is run when its code changes):

| Id | Trial | Settles |
|---|---|---|
| K-T1 | Render: the pod with `cdc.enabled` false is byte-identical to 0.5.2; with it true, chart and operator build the same pod (K12 golden); every refusal of section 7 | the template, the schema |
| K-T2 | The socket across containers: `kingresd` connects to the sidecar's socket in the `emptyDir` with `fsGroup` 10001; the runner's peer check by name accepts `kingresd` and refuses another uid | F8, section 3 |
| K-T3 | A PostgreSQL mirror and a MySQL mirror on a kind cluster of three: snapshot, stream, failover of a group, leader change (delete the leader's pod), resume from the committed position, no duplicate, no loss | sections 3, 6 |
| K-T4 | The driver paths: a derived image with a fake jar (checksum accepted); a download with a wrong checksum (the init container fails closed); a `driver_changed` after a digest change | section 4 |
| K-T5 | Security: the sidecar cannot read `/var/lib/kingres` (not mounted), runs as 10002, no capability, read-only root; the pod admission at the restricted Pod Security level | section 3 |
| K-T6 | Failure of the sidecar: kill the launcher, kill a JVM, exceed its memory limit, under write load on `kingresd`; the pod's readiness, the Services, the mirrors | section 3 (regular or native sidecar) |
| K-T7 | Egress: with a CNI that enforces NetworkPolicy, `restrict: true` and `allow` for the source only; the runner reaches the source and not another address; DNS and peers still work | section 9 (kind's default CNI may not enforce policy: **[Needs verification]**; the trial then runs with Calico or Cilium installed) |
| K-T8 | Loopback reach: from the sidecar, connect to `127.0.0.1:8091`, `:5432`, `:6432` and the internal port; every one must demand a credential | R3 |
| K-T9 | Upgrade: an image run of the operator with `cdc.enabled` and an active PostgreSQL mirror, the operator killed after each deletion (the T7 of phase 21 extended); both digests required; the mirror resumes; no rollback offered | section 8 |
| K-T10 | Staged changes: switch `cdc.enabled` on and off on a running cluster; `RestartRequired`; the refusal to disable while a mirror is active | section 8 |
| K-T11 | Two clusters, one MySQL source, equal mirror ids: the collision (expected today) and the fix if open question 8 is accepted | section 13 |
| K-T12 | A SQL Server and an Oracle mirror with a user-supplied driver on kind, one engine at a time | the runner image on the engines it is least tested on |

**What is rerun when:** a change to the template reruns K-T1, K-T5; a change to the launcher or the report reruns K-T2, K-T3, K-T6; a change to the operator's update path reruns K-T9; a change to a connector's code reruns only that engine's K-T3/K-T12 line and its existing source-engine trials. Nothing here reruns the whole cluster-test package. The measurement of throughput (phase 25 section 26) is **not** repeated on Kubernetes unless the open question 12 asks for it; the sidecar adds a Unix socket and no network hop, so the throughput is expected to equal the host's **[Needs verification]** one S-trial per engine, under the machine's rule that no benchmark runs while the owner has them off (RULES, phase 17).

## 16. Risks

| Id | Risk | Mitigation |
|---|---|---|
| R1 | The base defects (F1, F2, F3) mean a mirror on hosts of 0.5.x may already be refused or unreported; the Kubernetes work builds on a capability report that does not exist | Section 14 item 1 first; main session to confirm by a package install |
| R2 | A source's firewall cannot name a pod address (F17) | Documented, a note in the preflight, stable egress is the user's; open question 4 |
| R3 | A sidecar shares the network namespace, so the host's kernel address filter has no equivalent (F5) | The data volume is not mounted, authentication stands on every local port, K-T8 proves it, the guide says it plainly |
| R4 | An out-of-memory kill or a crash of the sidecar may make a pod not ready and remove a server from the Services | The launcher keeps the container up when a JVM dies, memory floor in the schema, K-T6 decides regular or native sidecar |
| R5 | Two images per release double the places where a digest can be wrong | The approval requires both; the operator patches both together; the status shows the sidecar's version per server |
| R6 | A driver download at pod start makes the pod depend on a vendor site | Fail closed and say so; the derived image is the recommended path |
| R7 | The pod's memory grows by the sidecar's limit on every pod, although only one pod runs runners at a time | Documented; `maxRunners` and the heap make the floor small; open question 9 |
| R8 | Replica id and slot name collisions between clusters (F15) | Section 13; cluster-unique ids in open question 8 |
| R9 | A user who restricts egress by `cdc.egress.restrict` breaks other features (anchors, backups, DNS) | An opt-in, the guide's template, the schema refuses wide ranges, the default stays off |
| R10 | The Debezium pin and the bundled JRE are a security-fix duty of the project (P25-4, 14 days); a second image is a second artefact to rebuild | The runner image is built from the same staging as the package, in the same release script; a fix is one patch release for both |

## 17. Open questions for the owner

Each has options and the recommendation of this design. None is decided; the answers go into the ADR.

**1. Where does the runner run?**
- (a) A sidecar container in every server pod, with its own slim image. *[Recommendation.]* Same protocol, no root, stronger isolation of the data than on a host; a few MB idle per pod.
- (b) A separate Deployment reached over mutual TLS. One workload gives one stable egress identity and its own network policy, but it needs a new transport and authentication for the credentials and a new component; a later release if the egress identity becomes the main complaint.
- (c) The `-cdc` image as the server image. Needs root in the pod; contradicts the pod security context. Not recommended.

**2. Name and tag of the runner image.**
- (a) `kingres/cdc-runner:<version>`, one image for both PostgreSQL majors (the runner does not depend on the major). *[Recommendation.]*
- (b) `kingres/kingres-cdc:<version>-pg<N>`, one per major, like every other image, to keep the set rule uniform.
- (c) Reuse `kingres:<version>-pg<N>-cdc` as the sidecar image by overriding the command. Carries PostgreSQL in the sidecar for nothing; not recommended.

**3. How do user-supplied drivers get in?**
- (a) A derived image and, as a convenience, an init container that downloads with a required SHA-256. *[Recommendation.]*
- (b) Only the derived image (smallest scope; no download code in the product).
- (c) Also a claim filled by a Job (more code, a second thing to keep equal across pods).

**4. The source's firewall and the egress address.**
- (a) Document the ways to get a stable egress address, add a preflight note, and build nothing. *[Recommendation.]*
- (b) The operator manages an egress object of a named CNI (Cilium or Calico). Couples the operator to products it does not own.
- (c) Choose the dedicated Deployment of question 1(b) for this reason.

**5. Egress restriction.**
- (a) Opt-in `cdc.egress.restrict`, default off, the user lists every destination. *[Recommendation.]*
- (b) Never in the chart; only documentation. Smaller, but the project then ships no way to bound the runner's reach.
- (c) On by default for clusters with `cdc.enabled`. Breaks anchors and backups for users who did not read the guide; not recommended.

**6. A Kubernetes Secret for the credential store's root key (`secrets.keySecret`).**
- (a) In 0.6.0 with this feature. *[Recommendation.]* The default key sits beside the sealed credentials on the same claim; source passwords are the most sensitive thing a mirror stores.
- (b) A later release; the guide says plainly what a claim snapshot carries.
- It also needs the config-only setting `secrets-key-file` to be settable by the chart (an environment variable or a generated file), a small change of `kingresd`.

**7. Is a native PostgreSQL mirror supported on Kubernetes without the sidecar?** It needs no runner (D2) but still needs the egress rules and the address-change note.
- (a) Yes, from 0.6.0, with `cdc.enabled` false. *[Recommendation.]* It is the cheapest way to test most of this design and it works today as far as the code goes (F1).
- (b) Only with the sidecar present, for one rule: "mirrors on Kubernetes need `cdc.enabled`".

**8. Cluster-unique replica ids and slot names** so that two clusters mirroring one source do not collide (F15). **Recommendation: yes, in 0.6.0**, derived from the cluster id and the mirror id; an additive change of `kingresd` that also helps the migration path of section 13. Without it, the guide's manual check is the only protection.

**9. The sidecar's default memory and `maxRunners`.** Default `maxRunners` 2 and a floor of 2176 MiB per pod (section 3) against the product's `maxMirrors` default of 4.
- (a) As proposed, with `kingresd` clamping `maxMirrors` to the report. *[Recommendation.]*
- (b) `maxRunners` 4 and 4.2 GiB per pod by default, to match `maxMirrors`: costs memory on every pod for a feature most clusters will not use.
- (c) Make the sidecar only exist on a labelled subset of pods and pin the leader there: not possible without a leader pin (ADR 0018).

**10. Enabling and disabling the sidecar on a running cluster.**
- (a) Staged as `RestartRequired`; the person restarts the pods; the operator refuses to stage a disable while mirrors are active. *[Recommendation.]* Consistent with K4 and K8.
- (b) A new, narrow exception: the operator may roll the pods for this one change. Breaks the rule that only a phase 19 run restarts a server.

**11. Which engines gate the release?** Phase 25 shipped "all six or none" (P25-1).
- (a) PostgreSQL, MySQL, MariaDB and SQL Server on kind are gating for Kubernetes; Oracle and Db2 are run once each on kind on the developer machine and a failure there is a question to the owner, not a silent drop. *[Recommendation.]* The runner is the same bits on every engine; the Kubernetes-specific risk is the pod, not the connector.
- (b) All six gating, as P25-1.
- (c) Only PostgreSQL and MySQL gating; the others "not tested on Kubernetes" in the guide.

**12. A throughput measurement on Kubernetes.** (a) No; one smoke figure per engine in K-T3. *[Recommendation.]* (b) Repeat S-trials per engine. Phase 17's pause on benchmarks applies until the owner lifts it.

**13. The 0.5.x defects of section 14, item 1.** (a) Fix on the maintenance branches as 0.5.3 once confirmed, because they affect hosts. *[Recommendation, if confirmed.]* (b) Fix only in 0.6.0 with this work.

**14. Native sidecar or regular container.** Decided by trial K-T6; no owner question unless the result is a surprise.
