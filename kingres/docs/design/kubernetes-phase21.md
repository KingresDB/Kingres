<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# KingresDB on Kubernetes (phase 21): a Helm chart and an operator: design

Status: proposed, 2026-11-29; **revised the same day after an independent review** (3 blockers, 9 major findings, 12 minor ones; each is answered where it applies: the operator's real reach in Kubernetes (16.7, Th10), the cluster's CA key (F33, 13.1, Th21), the real phase 19 design (15.1), the health endpoint's start order (F4), the peer refresh (C3), the formation's resume (13.1), the human confirmations of an upgrade (15.2), the quota operations (16.6), the secrets per purpose (13.3), the scale-down by more than one (R4)). Not implemented. It awaits the owner's answers to the open questions (section 24).
Builds on the container image of [packaging/README.md](../../packaging/README.md), the multi-server model of the control plane ([control-plane/README.md](../../control-plane/README.md), "Running several servers"), the failover of [ADR 0021](../adr/0021-failover-in-kingresd.md), the upgrade of phase 19 ([architecture.md](../architecture.md#phase-19-upgrade-of-a-cluster-from-the-console-added-2026-11-29), [guide/upgrade.md](../guide/upgrade.md)) and the memory of phase 20 ([memory-warmup-phase20.md](memory-warmup-phase20.md), [ADR 0049](../adr/0049-a-memory-calculator-bounds-the-shared-buffers-of-a-server-by-a-ceiling-of-its-physical-memory.md)). Its first task is this document, reviewed, before any code ([ADR 0016](../adr/0016-go-backend-react-frontend-openapi-first.md)).

The project owner asked on 2026-11-29 for two things: a Helm chart for installing KingresDB on Kubernetes, and an operator for installing it "cloud-native", like CloudNativePG. This note fixes what the chart and the operator are, what each may do, how a cluster is formed without a person, how the collisions with the behaviour of a StatefulSet are avoided, and what has to change in `kingresd`, the image and `kingres-cli` for any of it to be safe. The chart comes first ([K-a](#24-open-points-and-questions)); the operator is built on the same objects.

**The finding that shapes the whole design is not in the roadmap text.** `kingresd` writes the addresses of the other servers into `pg_hba.conf` as IP networks, resolved once, when a server is added or removed ([F16](#32-identity-and-formation-the-code)). A pod that is rebuilt gets a new IP address, and nothing in `kingresd` resolves the names again. Without a change in `kingresd` a cluster on Kubernetes stops replicating and routing at the first pod that moves (section 5, rule K3, change C3). This is why the design asks for a small change of `kingresd` as a precondition and does not pretend the image runs unchanged.

## Contents

1. Sources read
2. Scope, goals, what it does not do
3. Facts checked
4. The model: one pod is one server; who does what
5. Rules
6. Names, identity and addresses
7. The chart: objects
8. The pod: containers, probes, stop, security
9. Storage
10. Services, ports and the network
11. Several instances in one pod
12. Memory and CPU
13. Forming the cluster (security-critical)
14. The collisions with the StatefulSet
15. Upgrades
16. The operator
17. Changes to `kingresd`, `kingres-cli`, the image and the contract
18. Building, publishing, signing, versions
19. Interfaces: console, `kingres-cli`, roles, audit, alerts, metrics
20. Failure table
21. Tests
22. Measurements and spikes
23. Build order
24. Open points and questions

## 1. Sources read

| Source | What it settled |
|---|---|
| `kingres/packaging/docker/Dockerfile`, `entrypoint.sh`, `healthcheck.sh`, `compose.yaml`, `tokens.sh`, `build-image.sh` | The user, the first process, the stop sequence, the volume, the ports, the probes, the security options the compose file already uses, the identity a node is given by `KINGRES_SERVER_HOST`, the only place the setup token is read |
| `kingres/packaging/test/test-compose.sh`, `flow.sh`, `lib.sh` | A scripted formation of three servers by REST: `initCluster`, `addServer` with a pin, `joinCluster` with a right and a wrong pin; how the pin is read; the restarts and the stop of all nodes that already pass |
| `kingres/packaging/README.md`, `kingres/docs/guide/install.md` ("From a container image"), `kingres/docs/dev/releases.md` ("Push the images to Docker Hub") | What the image is, how it is published, that it is not signed, that the setup token is read with `docker exec` |
| `kingres/control-plane/README.md` ("Data directory layout", "Running several servers", "Standbys", "The client entry point", "Starting and stopping the instance") and `internal-api.md` | The identity of a server, the certificates, the trust rules in `pg_hba.conf`, the pin, the ports, the standby ports, the client entry point |
| `internal/config/config.go`, `internal/config/ha.go`, `cmd/kingresd/main.go`, `cmd/kingresd/internal.go` | Every setting the chart sets, the defaults of the lease and of the stop, the REST TLS files, remote setup, the stop mode |
| `internal/setup/setup.go`, `internal/cluster/init.go`, `join.go`, `member.go`, `internal/membership/add.go`, `remove.go`, `internal/instance/render.go`, `trust.go` | The setup token (how it is made and kept), what a join needs, where the IP networks of the peers are made and when, the 63-character limit of a server id |
| `internal/httpapi/handlers_core.go`, `handlers_setup.go`, `guard.go`, `internal/serverinfo/res_linux.go`, `internal/localsettings/localsettings.go`, `internal/instance/localsettings.go` | What `/healthz` and `/readyz` answer, who may read the pin, what `kingresd` reads as the memory of the machine, how the quota becomes `shared_buffers` |
| `internal/standby/agent.go`, `internal/failover/steps.go`, `internal/clientproxy` | The standby ports, that the shard catalog names a node by host and port (so a promoted standby is reached at its standby port by every server) |
| `kingres/api/openapi.yaml` (0.3x) | `getHealth`, `getReadiness`, `getNodeState`, `initCluster`, `joinCluster`, `addServer`, `drainServer`, `removeServer`, `failoverServer`, roles of each operation |
| `kingres/control-plane/internal/cli` (`commands.go`, `app.go`, `commands_auth.go`) | What `kingres-cli` can do today (no setup commands), how it takes a CA file and a password |
| `kingres/control-plane/DEPENDENCIES.md`, `kingres/docs/dev/coding-standards.md` (section 3), `repository-layout.md` | The dependency policy, where `kingres/deploy/` was foreseen |
| `kingres/docs/architecture.md` (phases 19, 20 and the roadmap text of phases 21 to 24), `guide/upgrade.md`, ADR 0021, 0035, 0036, 0049 | The phase 19 run and the mixed-version rules, the phase 20 memory ceiling, the authority of `kingresd` |
| `kingres/packaging/deb/kingres.service` | The sandbox the packaged service runs in (the container has to be at least as strict) and `TimeoutStopSec` |
| P19D: `cluster-upgrade-phase19.md` on branch `p19-upgrade` (sections 1, 5, 9, 12, 16) | The run as one durable task `cluster.upgrade`, its frozen steps, the state `cluster_upgrade_state = mixed` that blocks `server.add` and others, the order (the manager leader's server last, the others by id), the human confirmations of the start request, Q5 (a cluster with a container server is refused), the helper's `packaging` report |
| `internal/cli/coverage.go`, `internal/cli/commands.go:208` | That the setup operations are excluded from the CLI's coverage rule on purpose and are reachable with `api call`; `node state` exists |
| `control-plane/README.md` lines 1010, 1233, 3202; `openapi.yaml` (`getCaEscrow`, `setCaEscrow`, `updateThisServerSettings`) | Where the CA key lives, that its escrow is off until an administrator switches it on, the roles of those operations |
| The compose-based tests of the image (`packaging/test`) | That the image passes `docker stop`, `restart`, stop of all nodes, with `read_only`, `cap_drop ALL`, `no-new-privileges` |

Not read, because it does not exist in the repository today: any Kubernetes manifest, Helm chart or operator code (`kingres/deploy/` was foreseen by [dev/repository-layout.md](../dev/repository-layout.md) and is empty).

**Phase 19 has a design**, on the branch `p19-upgrade` (`kingres/docs/design/cluster-upgrade-phase19.md`, proposed 2026-11-29, with ADR 0038 and 0039 and the code of a root-owned helper under `kingres/verifier`). It is not on `kingres-18` yet, so the relative link of this document cannot point to it; it is cited here as "the phase 19 design" (P19D) with its section numbers. The first version of this document said no such design existed; that was wrong, and section 15 is rewritten against it: **phase 21 asks phase 19 to change four things (15.1, A1 to A4), and that is an open point, not an assumption** (15.1, section 24).

## 2. Scope, goals, what it does not do

**Goals.**

1. A Helm chart that installs a KingresDB cluster of N servers on Kubernetes, forms it without a person, and is safe by default (TLS on the REST port, no root, no capabilities, a read-only root file system, a network policy).
2. An operator with a custom resource that does the same declaratively, adds servers, removes servers through a drain, and carries out an upgrade by replacing the image in the order phase 19 defines.
3. Neither of them takes over any job of `kingresd`: failover, fencing, standby building, membership, the restart order of the instances, the settings of PostgreSQL stay in `kingresd` ([ADR 0021](../adr/0021-failover-in-kingresd.md)).
4. The operator is not on the path of the data and not on the path of a failover: with the operator stopped or deleted the cluster runs, fails over and serves as before.
5. No build service, no hosted CI: the chart, the operator and their tests are built and run on a developer's machine, on a local Kubernetes (kind or k3d).

**Decisions of the owner that this design implements.** The owner's words of 2026-11-29: "a Helm chart for installing on Kubernetes, and an operator for installing cloud-native, like CloudNativePG". The roadmap text of phase 21 adds the recommendations K-a to K-g, which this design confirms or argues against with evidence (section 24). The standing conditions of the project hold: off until switched on where a feature is optional (the operator is an optional install; the chart works without it), nothing restarts a server or fails over by itself (section 5, K1), credentials stored encrypted and never shown (section 13), every REST change also in `kingres-cli` (section 17), both PostgreSQL majors, no core patch, no extension that duplicates a job, no build service.

**What it does not do.**

- It is not a second failover manager (no Patroni-like loop, no promotion, no fencing, no `pg_rewind`, no slots).
- It does not create databases, roles, tables or grants as Kubernetes resources in the first version ([K-g](#24-open-points-and-questions)).
- It does not back up (phase 22), clone (phase 23) or transfer (phase 24). A volume snapshot of the cloud is not a backup of a cluster of several groups; the guide says so.
- It does not move a cluster between PostgreSQL majors (no such procedure exists, [guide/upgrade.md](../guide/upgrade.md)).
- It does not offer a Kubernetes Ingress or Gateway for the PostgreSQL protocol (it is not HTTP), and no Ingress object for the console in the first version (K-e).
- It does not run the image on arm64 (K-f) and does not support OpenShift's restricted-v2 uid assignment in the first version (the image runs as the fixed uid 10001, see F2).
- It adds no admission webhook. Validation is the CRD's own schema and CEL rules plus the operator's re-check, so that the operator needs no serving certificate and no webhook configuration.
- No volume expansion, no node-pool replacement automation and no cross-cluster (multi-region) topology in the first version. They are listed as later increments (section 23).

## 3. Facts checked

Each fact was read in the read-only worktree at the time of writing (`a83969377a`, the branch `kingres-18`; the version of a file on `kingres-19` is the same unless stated). The paths are repository paths.

### 3.1 The container image

- **F1. The first process is `tini`, then a shell entry point.** `ENTRYPOINT ["/usr/bin/tini", "--", "/usr/local/bin/kingres-entrypoint"]` (`packaging/docker/Dockerfile:159`); the entry point starts `kingresd "$@" &` and keeps its pid (`entrypoint.sh:35`), traps TERM and INT and forwards TERM to `kingresd` (`:44`), and, when `kingresd` has exited, runs `kingresd "$@" -stop-instances` and exits with `kingresd`'s status (`:55`). `kingresd` leaves its PostgreSQL instances running when it exits (they are independent processes, `control-plane/README.md` "What happens to the instances when kingresd stops", line 637), so the container's stop sequence is: signal, `kingresd` shuts down (at most `ShutdownTimeout`, 15 s, `config.go:362`), then a fast shutdown of every instance (`-stop-instances` has its own budget of 2 minutes, `cmd/kingresd/main.go:205-207`). **The worst case of the stop is therefore about 135 s, not the 120 s of `STOPSIGNAL`'s comment and of `compose.yaml:53`**; a stop that is cut short is a crash recovery at the next start, which is safe but slow. The chart's default is 180 s (rule K9).
- **F2. The user is `kingres`, uid and gid 10001, home `/var/lib/kingres`, shell `nologin`** (`Dockerfile:90-93`, `USER kingres:kingres` at `:150`). The directory `/var/lib/kingres` is created mode 0750 and is the only `VOLUME` (`:152`). A volume that is not writable by uid 10001 stops the server at start.
- **F3. Ports.** `EXPOSE 8091 5432` (`Dockerfile:153`); `KINGRES_LISTEN=0.0.0.0:8091` (REST and console, plain HTTP unless `KINGRES_TLS_CERT_FILE` and `KINGRES_TLS_KEY_FILE` are set, `config.go:244-247`), `KINGRES_PG_PORT=5432`, `KINGRES_PG_LISTEN=0.0.0.0`, `KINGRES_ALLOW_REMOTE_SETUP=true` (`:122-129`). The internal mutual-TLS API is **off in the image** and is switched on by `KINGRES_INTERNAL_LISTEN`, which has to be the REST port plus one (`compose.yaml:47`; `cluster.InternalAddressOf`, `internal/cluster/join.go:45`; `main.go:182-185` logs a warning when it is not). Standby instances take the first free port from `pg-port + 1000` up to 499 ports on (`internal/standby/agent.go:273-310`; `standby-port-base` and `standby-port-end`, `internal/config/ha.go:172`).
- **F4. The probes.** The image's `HEALTHCHECK` runs `kingres-healthcheck`, which asks `GET /api/v1/readyz` on `127.0.0.1` at the port of `KINGRES_LISTEN` over **plain HTTP** (`healthcheck.sh:16-24`); it would fail on a server that has `KINGRES_TLS_CERT_FILE` set, which is irrelevant for Kubernetes (the kubelet runs its own probes) and is left as it is for Docker users (an optional change C6 makes it ask over TLS). `/healthz` answers 200 while the process is serving (`internal/httpapi/handlers_core.go:129`, `openapi.yaml:103`), **but `kingresd` starts serving HTTP late**: the listening socket is opened at `cmd/kingresd/main.go:440`, then `svc.Resume` (`main.go:557`, `internal/cluster/cluster.go:268`) starts the instance and waits for it for up to 2 minutes, and only after that `srv.Serve` or `srv.ServeTLS` runs (`main.go:660`). During crash recovery or a slow start the kernel accepts connections and nothing answers, so `/healthz` is not an answer to "the process is alive" in that window; and when `Resume` fails, `kingresd` returns an error and the container exits (the entry point then stops the instances, F1); `/readyz` answers 503 while the server is starting or stopping, and, for a node that is not uninitialized, **whenever the local PostgreSQL instance cannot be reached**, except when the instance was stopped on purpose with `stopThisServerInstance` (`handlers_core.go:138-163`, `openapi.yaml:122`). An uninitialized node is ready (`:134-137`). Both are served without authentication (`guard.go:189`, `probeOps`).
- **F5. The compose file already runs the image under the settings Kubernetes should use:** `read_only: true`, a tmpfs on `/tmp`, `cap_drop: ALL`, `no-new-privileges` (`compose.yaml:55-61`), and `stop_grace_period: 120s` (`:53`), with fixed host names as the server ids (`:75`, `:91`, `:107`). The compose tests pass with these options ([packaging/README.md](../../packaging/README.md), the compose section).
- **F6. The setup token is made by `kingresd` at the first start and read by a person with `docker exec`.** It is 24 random bytes as 48 hexadecimal characters, written to `<data-dir>/setup-token` (mode 0600) while the node is uninitialized (`internal/setup/setup.go:150-175`). An existing file with at least 32 characters is **kept and used as it is** (`setup.go:154-159`); a shorter one is replaced (`setup_test.go:67`). A node that is not uninitialized removes the file (`setup.go:105-107`). There is no setting that supplies the token. `tokens.sh:38` and `test-compose.sh:156` read the file with `docker exec`.
- **F7. The image is built for amd64 only and is not signed** ([guide/install.md](../guide/install.md), "From a container image"; `releases.md:130`). It is published to Docker Hub by hand after the release (`releases.md:133-141`) as `kingres/kingres:<version>-pg18` and `-pg19`, plus `latest-pg18` and `latest-pg19`; the version is in the labels `org.kingres.version`, `org.kingres.postgresql.version` and `org.kingres.postgresql.major` (`Dockerfile:139-148`). `kingres-cli`, `kingres-watchdog` and `kingresd` are in `/opt/kingres/bin` (`packaging/build/build.sh:372-376`), which is on the image's `PATH` (`Dockerfile:129`).
- **F8. The packaged service is stricter than a default container:** `NoNewPrivileges=yes`, an empty `CapabilityBoundingSet`, `ProtectSystem=strict`, `ReadWritePaths=/var/lib/kingres`, `LimitCORE=0`, `TimeoutStopSec=120s` (`packaging/deb/kingres.service:53,75,84-85`). The pod has to be at least this strict (section 8).

### 3.2 Identity and formation: the code

- **F9. `server-host` is the identity of a server.** It is the server id in the catalog, the common name and the first subject alternative name of its certificate (the other names are `localhost` and `127.0.0.1`, `internal/cluster/init.go:195-197`), the name in `pg_ident.conf` (`kingres_nodes`, `internal/instance/trust.go:22`), and the host that the other servers dial for its internal API (`join.go:45`, `README.md:744`: "every server name must resolve, from every other server, to the address its instance listens on"). Its default is the machine's host name (`config.go:308`). When a server is added the leader checks that the id it calls itself resolves to the host it was reached at (`internal/membership/add.go:300`, `hostMatches` at `:349`) and refuses an id that already belongs to a member (`ErrExists`, `membership/add.go:121`). **A server id is limited to 63 characters** by the pg_hba and pg_ident writer (`internal/instance/render.go:55`) and may not contain `, # " \` or controls. No procedure changes a server's id; a server that must have another one is removed and added again.
- **F10. A pod's own host name is not resolvable by the other pods.** (Kubernetes behaviour, **[Needs verification]** on kind in test T3.) A StatefulSet pod has the host name `<set>-<ordinal>`, and the DNS name that the other pods can resolve is `<set>-<ordinal>.<headless-service>.<namespace>.svc[.<cluster-domain>]`. The default of `server-host` would therefore not work, and the id has to be set from the downward API.
- **F11. `initCluster`** (`openapi.yaml:344`, `internal/cluster/init.go`) needs the setup token in `X-Setup-Token`, a cluster name, an administrator (name and a password of 12 to 1024 characters), `dataPaths.dataDirectory` equal to the data directory of the server, and `memoryQuota.totalMegabytes` between 512 and 16 Mi (`init.go:46-100`; the walDirectory and logDirectory must be null, `:82-88`). It runs as a task whose steps are idempotent and that "reuses the instance and the service credentials that already exist" when it is called again after an interruption (`README.md` "Recovering from an interrupted setup", line 626). The step that needs the administrator's password cannot resume without a second call.
- **F12. Two ways to add a server, both ending in the leader's task `server.add`.** `addServer` (`POST /servers`, `kingres_admin`, `openapi.yaml:845`): the administrator names the new server's REST address and gives **its setup token**; the leader asks the new server to join; the body can carry `expectedFingerprint` (and the header `X-Kingres-Pin-Sha256`), the pin of the new server's **bootstrap** certificate. `joinCluster` (`POST /setup/join-cluster`, `openapi.yaml:384`): the new server is told the address of an existing server and **the administrator's name and password**, and sends them to that server's internal API; the pin is the existing server's cluster certificate. Since 0.6.0 a pin is required in both unless the request says `allowUnpinned: true` (`internal/api/core.go:213-233`, `README.md:787`). The two scripted flows are in `test-compose.sh:241-289`.
- **F13. Where the pin comes from.** An uninitialized server's internal API presents a self-signed bootstrap certificate, whose SHA-256 fingerprint is logged at start (`"internal API bootstrap certificate","sha256":...`, `cmd/kingresd/internal.go:96`; `test-compose.sh:227`) and is the SHA-256 of `pki/bootstrap.crt` (`test-compose.sh:228`). The same fingerprint is the field `internalFingerprint` of `GET /setup/state`, **given only to a caller on loopback or to a caller that presents the setup token** (`handlers_setup.go:62-100`, `setupAudience`), because "a pin only protects when it was read through another channel than the one it protects". The fingerprint of a server of a cluster is that of `pki/server.crt`.
- **F14. Setup operations are limited to loopback unless `allow-remote-setup` is true** (`guard.go:208-212`, `main.go:315`); the image sets it to true, so that a published port reaches the wizard (`Dockerfile:112-116`). Wrong tokens are rate limited per client address (`guard.go:212`). A node that is no longer uninitialized answers 422 `node_state_invalid` to setup calls (`guard.go:203-205`).
- **F15. The internal API listens only with mutual TLS** (`cmd/kingresd/internal.go:186`, `internal-api.md`); a server that is not in a cluster presents its bootstrap certificate and a server of a cluster presents the cluster certificate. **Every server of a cluster is fully trusted by every other** (`README.md:835`, "design D3"): a server can claim any identity in a forwarded call, and the instances accept the certificate of any server as any database role.
- **F16. The trust rules of the instances are IP networks, resolved when the trust is applied.** `ApplyTrust` resolves every peer's server id to its addresses with the system resolver (`internal/cluster/member.go:262-299`, `resolveCIDRs`) and writes `hostssl all all <cidr> cert map=kingres_nodes` and the same for `replication` into `pg_hba.conf` (`internal/instance/trust.go`, `hbaLines`; `README.md:824-835`). **`ApplyTrust` is called only by the membership tasks:** at `server.add` and `server.remove` and by the instance creation of a new server (`internal/membership/add.go:649-682`, `remove.go:266`; the only other caller is the receiving side of the leader's `trust` call, `internal/membership/handle.go:104`). Nothing re-resolves the names later. The guide states the consequence for names: "DNS changes need the trust rules to be applied again (any membership change does that)" (`README.md`, "Limits of this increment", line 874). The heartbeat peer matcher of the client entry point does re-resolve every 30 s (`cmd/kingresd/ha_proxy.go:196`), which shows that the code has the habit and that only the trust rules lack it.
- **F17. A cluster can be formed and operated with REST only**: `test-compose.sh` does it for three servers, with a right pin, a wrong pin (refused before the token or the password is sent, the token stays valid, `:272-284`), a restart of a non-leader node, a stop of one node with writes, and a stop and start of all nodes (`:401-475`). The leader's `server.add` task takes the new server through: certificate, instance, trust everywhere, roles, databases with their extensions, `kingres.add_node`, record, finish (`README.md:760-775`).
- **F18. A removed server resets itself** to `uninitialized`, deletes its instance, key and certificates and gets a new setup token (`README.md:837-850`, "Removing a server"; `removeServer` is refused with 409 for the server of the map group, `server_owns_buckets` and others, `openapi.yaml:7219`). A pending server without a task is forgotten by the leader after 15 minutes (`README.md:864`).

### 3.3 The authority of `kingresd`

- **F19. `kingresd` holds failover and everything around it.** Leases with a duration of 10 s, a renewal every 2 s and a margin of 3 s (`internal/config/ha.go:86-93`), fencing by markers and a watchdog program that outlives `kingresd` and stops a primary whose lease ran out (`internal/lease`, ADR 0021 "Update 2026-11-21"), standby placement on the next servers of a ring (`internal/standby/placement.go`, `README.md` "Standbys"), a failover task with a proof (`internal/failover`), automatic failover as a setting that is **off by default** (`ClusterSettings.autoFailover.enabled`, `openapi.yaml:13001`; ADR 0021 "Decision"), the restart order of the instances at a package upgrade as a recommendation of the guide (`guide/upgrade.md:65`). A server that is lost to the leader's failure detector after the failure timeout (10 s, `ha.go:88`) is `dead`.
- **F20. The shard catalog names a node by host and port, and a promoted standby is reached at its standby port.** `internal/failover/steps.go:1387-1437` looks the nodes of a group up by `Host` and `Port` in `kingres.node`; the standby instance of a group runs at the first free port from `pg-port + 1000` on its server (F3), and after a promotion that instance is the group's primary. **Every other server must therefore reach every port of that range on every server**, not only 5432 (the NetworkPolicy of section 10 allows the range).
- **F21. A drain is a task of kind `rebalance`.** `drainServer` (`kingres_ops`, `openapi.yaml:1144`) moves every bucket off a server, relocates the standbys hosted on it, hands the map group over by a planned switchover when the server runs it, and, with `removeWhenDone`, removes the server; it is refused with 409 for the last server, for a map group that cannot be handed over, for a degraded group and in other cases (`openapi.yaml:1155-1170`); `previewServerDrain` shows what stands in the way. A cluster-wide task takes the list of servers when it starts (`README.md:875`), so a server that joins in the middle of `database.create` is not part of it.
- **F22. The client entry point** (`client-listen`, `client-standby-listen`) is off unless set, and the image and both packages do not set it (no `client-listen` in `packaging/`, searched). With it on, a connection to server A is forwarded to A's primary when A holds its lease, and otherwise to the entry point of the next server of the ring; the instance sees `127.0.0.1` as the client address, so address rules of the network access page do not match the real client, and TLS names are those of the instance that answers (`README.md` "The client entry point"). Without it a client that dials a server's port 5432 reaches that server's own primary instance, and a server whose primary has failed over to another server answers nothing on 5432 (its instance is fenced or stopped), which `/readyz` reports as not ready (F4).
- **F23. A session lives in the memory of the server that issued it**; a token of one server is not valid on another (`test-compose.sh:304-318`). Sessions last 8 h by default (`config.go`, `SessionTTL`). A caller that talks to several servers signs in on each.

### 3.4 Memory and CPU

- **F24. `kingresd` reads the memory of the machine from `/proc/meminfo` (`MemTotal`) and nothing else.** `serverinfo.Resources` (`internal/serverinfo/res_linux.go:67-92`) reports `MemTotal` as `memory.totalBytes` and `MemTotal - MemAvailable` as used; **no cgroup file is read anywhere in the control plane** (searched: no `memory.max`, `memory.limit_in_bytes`, `cgroup`). Inside a container `/proc/meminfo` shows the memory of the **node**, not the container limit (Linux behaviour; a runtime that mounts `lxcfs` is the exception, **[Needs verification]** on kind in test T10). The CPU count is `runtime.NumCPU()` (`:51`), the affinity of the process, not the quota of the cgroup.
- **F25. This is not right under a container memory limit, in three places.** (a) The check that refuses a quota larger than the machine (`localsettings.go:318`, error `exceeds_memory`) compares with the node's memory, so a quota of 64 GiB is accepted in a container limited to 8 GiB. (b) The monitor's alert on available memory (`internal/monitor/runner.go:95-96`) computes a percentage of the node's memory. (c) The phase 20 calculator and its ceiling ("default 50 percent of the physical memory of a server", ADR 0049) would take `MemTotal` of the node, so the ceiling is meaningless in a pod. The quota itself is only a number that the administrator or the setup gives (`init.go:66`, `join.go:80`, `join.go:108` default 1024 MB when a join gives none): `shared_buffers` is a quarter of it, `effective_cache_size` half, `maintenance_work_mem` a sixteenth, at most 2 GiB, **for each instance of the server** (`internal/instance/localsettings.go:16-22`; architecture, phase 20, "What exists today"). PostgreSQL itself does not read the container limit; it uses the settings it is given.

### 3.5 Upgrades

- **F26. Today an upgrade of a package restarts the service and with it the database; the guide's order is a recommendation** (servers that hold only standbys first, the manager leader last, one at a time; **the phase 19 design dropped "standbys first" because in the chained placement it selects nothing, F27**, then the extension updates in every database on every server, with the three routing settings switched off while versions are mixed, [guide/upgrade.md](../guide/upgrade.md) lines 21, 43-49, 62-68). No switchover and no restore of preferred primaries may run while versions are mixed (`versionMismatch`). There is no downgrade, no rollback, no move between majors (`upgrade.md:11-12`).
- **F27. Phase 19 is designed (P19D, on the branch `p19-upgrade`) and not built, and it differs from the roadmap text on four points that matter here.** (a) **Container servers are refused:** "A server that runs from the container image has no helper; the console says the image has to be replaced; a cluster with such a server is not upgraded from the console" (P19D section 4; preflight P3 "no server runs from the container image"; owner question Q5, "Refuse the whole run and say which server"). (b) **The order:** the roadmap's "servers that hold only standbys first" selects nothing in the chained placement, because every server is the primary of its own group; P19D orders the manager leader's server last and the others by id, recomputed from the topology before each server (section 9, "The order of the servers"). (c) **The fact about the installed form** is reported by the helper's `status` as `packaging` (`image`, `deb`, `rpm`). (d) **The run** is one durable task `cluster.upgrade` with a frozen list of steps (a restore point, the routing settings off with a durable record, `Install on <server>`, `Wait for <server>`, the migration of the system database, the extension updates, the settings back, a final check); the cluster state `cluster_upgrade_state = mixed` from the first install to the final check **blocks `server.add`**, `server.remove`, rebalance, table operations, planned switchover and others; the start request carries what the administrator confirmed (a backup exists and is restorable, the outage accepted per group, the typed target version, a visibility gap). `Wait` requires every instance running, every standby in sync and back in `synchronous_standby_names`, and the server's own version reported (P19D section 9). Section 15 says what phase 21 needs from that.
- **F33. The CA key of the cluster is one file on one volume.** `<data-dir>/pki/ca.key` of the server that created the cluster (`control-plane/README.md:1010`); without the escrow, a manager leader that does not hold the key raises `certificateAuthorityUnavailable` and answers `renewServerCertificates`, `revokeServerCertificates`, `addServer`, `joinCluster` and `removeServer` with an error until someone restores the file from a backup (`README.md:1233`). The escrow (a sealed copy on the servers that can become leader) is **off until an administrator switches it on** with `setCaEscrow` (`kingres_admin`, `README.md:3202`: "an operator decision: every recipient's disk can then hold the CA key"). Server certificates are valid for 8760 h by default (`certificate-lifetime`, `config.go`) and are renewed by the leader's CA, so a cluster that has lost its CA key stops working at the first expiry, a year after the last renewal at most. In a pod this key is on the claim of pod 0 (or of the server that created the cluster), which is a volume like any other for Kubernetes.

### 3.6 Dependencies and publication

- **F28. The control plane has six direct dependencies** (pgx, jsonschema, yaml, x/sys, x/term, x/text, `kingres/control-plane/go.mod`), and a policy of "standard library first" with a licence check and an ADR or work-log note for every new module (`docs/dev/coding-standards.md:176`; `DEPENDENCIES.md`). An operator needs the Kubernetes client libraries, which are many modules; they must not enter `go.mod` of the control plane (section 18).
- **F29. Nothing for Kubernetes exists.** `kingres/deploy/` and `kingres/ci/` are "not part of the current tree" and, when needed, go under `kingres/deploy/` (`docs/dev/repository-layout.md:51`). The project uses no hosted CI and never GitHub Actions (`dev/testing.md:38`, `releases.md`).
- **F30. The release is two tags (`kingres-<version>-pg18`, `-pg19`) with signed `kingres-SHA256SUMS`** listing the packages and the image archives by plain names (`releases.md:63`, `:102-115`); `release.sh` never pushes and never logs in. Images go to Docker Hub by hand with `--password-stdin` (`:133-141`).
- **F31. A server id may not be longer than 63 characters (F9) and a certificate's common name carries it.** The chart computes the id and refuses to render when it is longer (rule K2).
- **F32. `kingres-cli` has `node state` (`getNodeState`, `internal/cli/commands.go:208`) and reaches the other setup operations through the generic `api call` with `--secret-header X-Setup-Token=FILE`.** The setup operations (`checkSetupToken`, `initCluster`, `joinCluster`) are excluded from the CLI's coverage rule **on purpose** (`internal/cli/coverage.go:26-30`, `reasonSetup`: "first-run setup of a node: done once in the setup wizard"). `kingres-cli` reads `KINGRES_URL`, `KINGRES_CA_FILE`, `KINGRES_USER` and `KINGRES_PASSWORD` (`internal/cli/app.go:64-65`, `commands_auth.go:25-54`) and takes a setup token for `server add` from `KINGRES_SETUP_TOKEN` or a file (`commands.go:52-53`).

### 3.7 Facts about Kubernetes and third-party tools (from general knowledge; none is in the tree)

Each is marked and has a test in section 21.

- **P1 [Needs verification, T3].** A StatefulSet with `serviceName` and a headless Service gives each pod a stable DNS name `<pod>.<service>.<ns>.svc.<cluster-domain>`; the short form `<pod>.<service>.<ns>.svc` resolves through the pod's search path.
- **P2 [Needs verification, T3].** The Endpoints of a headless Service contain only ready pods unless `publishNotReadyAddresses: true`; a pod whose `/readyz` is 503 (F4) would otherwise have no DNS name for the other pods. **Uncertain:** whether a pod that has a deletion timestamp (the 135 s of its graceful stop, F1) stays in the Endpoints of a headless Service with that flag; as far as the reviewer and I recall the Endpoints controller leaves terminating pods out and EndpointSlices mark them `terminating`. If the name of a stopping pod disappears, every server that is stopping cannot resolve its peers while it stops, which matters for C3 (resolution must not be fatal) and for a stop of all pods (T2, T3 resolve the name of a terminating pod from another pod).
- **P3 [Needs verification, T1].** A StatefulSet recreated pod keeps its name and volume claim and gets a new pod IP address in the usual CNI plugins. A pod on an unreachable node is not replaced by the StatefulSet controller until it is force-deleted (the controller's at-most-one rule for a name), and the node controller evicts it only after the toleration time of the `not-ready` and `unreachable` taints (300 s by default).
- **P4 [Needs verification, T8].** `podManagementPolicy: OrderedReady` creates pod N only when pod N-1 is Ready; `Parallel` creates and deletes all pods at once. `updateStrategy: OnDelete` never replaces a pod by itself when the template changes; `RollingUpdate` replaces from the highest ordinal downward and honours `partition`. Scale-down removes the highest ordinal first.
- **P5 [Needs verification, T9].** The default size of `/dev/shm` of a container is 64 MiB; PostgreSQL's dynamic shared memory (parallel query, parallel hash join) uses `/dev/shm` with `dynamic_shared_memory_type = posix` (the default on Linux), and fails with "could not resize shared memory segment" when it is too small. A `medium: Memory` emptyDir mounted on `/dev/shm` is counted against the container's memory limit.
- **P6 [Needs verification, T10].** With cgroup v2 and Kubernetes of a recent version, a container that exceeds its memory limit is OOM-killed as a group; the page cache of the container's files is charged to its cgroup but is reclaimable before the kill. The Go runtime's `GOMAXPROCS` follows the cgroup CPU limit from Go 1.25; `kingresd` is built with Go 1.27.4 (`go.mod`).
- **P7 [Needs verification, T11].** The kubelet's HTTPS probes do not verify the server certificate; probe traffic from the kubelet to a pod is not blocked by NetworkPolicy in the common CNI plugins (some plugins differ).
- **P8 [Needs verification, T12].** The API fields the chart uses and the Kubernetes version in which each became stable: StatefulSet `persistentVolumeClaimRetentionPolicy` (beta and on by default from 1.27, stable in 1.32; `Retain` is also the behaviour without the field, so the chart omits it on a cluster that lacks it), `minReadySeconds` (1.25), NetworkPolicy `endPort` (1.25), PodDisruptionBudget `unhealthyPodEvictionPolicy` (1.31), probe-level `terminationGracePeriodSeconds` (1.28), CEL validation rules in a CRD (1.29). The supported range (K-d) follows from the oldest of them that is used.
- **P9 [Needs verification, T13].** Docker Hub stores OCI artifacts, so `helm push` to `oci://registry-1.docker.io/kingres` creates a repository named like the chart; a repository holds one kind of artifact per tag namespace in practice, so a chart must not share the repository `kingres/kingres` with the image (section 18).
- **P10 [Needs verification, T14].** cert-manager issues one certificate with a wildcard name; its CSI driver can issue a certificate per pod with the pod's name in the request. The project does not depend on either.
- **P11 [Needs verification].** controller-runtime and client-go are Apache-2.0 licensed; the tree of modules that a controller-runtime operator pulls in is large (section 18 counts it with `go list -m all` before the choice is final).

## 4. The model: one pod is one server; who does what

**One pod is one KingresDB server, with all its instances inside (K-c).** The code settles this; it is not a preference.

- The unit of membership is a server: the catalog, the certificates, the trust rules, the grantors of the leases, the failure detector and the placement of standbys all work on server ids (F9, F19). A server never holds two instances of one group, and the standbys of a group go to the next servers of a ring ("Standbys", `control-plane/README.md`).
- A server runs one `kingresd`, which supervises its own primary and the standbys of other groups as independent processes that survive the manager (F1, "What happens to the instances when kingresd stops"). One pod per instance would need one `kingresd` per instance, a server id per instance, and a redesign of where standbys live and of how a promoted standby is reached (F20); the roadmap text itself notes this cost.
- The lease is the safety of a group. Its holder is the `kingresd` next to the primary, with a watchdog that outlives it (F19). Putting the primary and the manager in different pods would separate the process that renews a lease from the process it protects.

So a pod is the unit that Kubernetes starts, stops, schedules and restarts, and the server is the unit that KingresDB adds, drains and removes. They are the same thing with two names: the pod `<name>-<n>` is the server whose id is its DNS name (section 6).

**Who does what.** The table is the rule of the design; section 5, K1, makes it testable.

| Job | Done by | Notes |
|---|---|---|
| Promote a standby, fence a primary, take or hand over a lease, decide a server is dead | `kingresd` | Never the chart, never the operator, never a Kubernetes controller. Automatic failover stays the cluster setting it is (off by default, K-i) |
| Build, rebuild, place and remove standbys, create replication slots | `kingresd` (`standby.reconcile`) | |
| Add a server (certificates, trust, roles, databases, `kingres.add_node`), remove a server, drain it | `kingresd` (`server.add`, `server.remove`, `rebalance` with `drainOnly`) | The operator (or the chart's job) only asks for them through REST |
| Write `pg_hba.conf`, `pg_ident.conf` and the managed settings; start and stop the instances | `kingresd` | The operator never runs a command in a pod and never writes a PostgreSQL file or setting |
| The order of the restarts of an upgrade, the preflight, the extension updates, the routing settings in the mixed window | `kingresd` (phase 19's run) | The operator is the hands: it replaces the image of the pod that the run names (section 15) |
| Create and delete pods, volume claims, Services, a PodDisruptionBudget, a NetworkPolicy, Secrets of its own | The chart (once, by Helm) or the operator (continuously) | The only things Kubernetes objects are for |
| Decide when a pod may be deleted | The operator, after `kingresd` says the server may go (drained and removed, or the upgrade run names it) | A chart alone cannot; section 14 says what a chart alone leaves to the person |
| Form a cluster from empty pods | The chart's Job or the operator, with the same code (section 13) | |
| Anything an administrator does later (databases, roles, grants, network rules, settings, rebalance) | The console, `kingres-cli`, REST | Not the chart's values and not the resource (K-g) |

## 5. Rules

Each rule has its mechanism and its test (section 21). The tests of the rules are written before the code of the step that implements them.

**K1. Neither the chart nor the operator is an authority of the cluster.** They never call an operation that promotes, fails over, fences, restores preferred primaries, changes a PostgreSQL setting or a managed network rule, restarts an instance (`restartThisServerInstance`, `restartPendingInstances`) or starts a rebalance, except the drain of a server that is to be removed (`drainServer`, which is `kingresd`'s own task) and the calls of formation (`addServer`, `removeServer`, `initCluster`, once `replaceNetworkAccess` and `updateClusterSettings` with the values the user wrote in `initial`, once `setCaEscrow` if the owner decides so (K-n), and `updateThisServerSettings` for the memory quota derived from the container limit and for nothing else). Mechanism: the operator's REST client is a closed table of the operation ids it may call (section 16.6), compiled in; a unit test compares the table with `kingres/api/openapi.yaml` and fails when it holds an operation outside the allowed list. Test: T20 (the table), T21 (kill a pod that holds a primary while the operator runs and check that the only reaction of the operator is to wait; any failover is `kingresd`'s).

**K2. A server's id is its stable DNS name and nothing else.** The id is `<pod>.<headless-service>.<namespace>.svc` (the form without the cluster domain, so that the identity does not depend on `cluster.local`), set through `KINGRES_SERVER_HOST` from the downward API; it is at most 63 characters (F9), and the chart and the operator refuse to render or create when the longest name (`<name>-<maxOrdinal>`) would exceed it. The namespace and the name of the release or resource are therefore part of the identity of every server and cannot change in place; the guide says "a rename is a new cluster". Test: T3 (the id of each pod resolves from every other pod and is the id in `listServers`), T22 (a name that is too long is refused at render and by the CEL rule of the CRD).

**K3. Server addresses are re-resolved by `kingresd` when it runs on Kubernetes.** Precondition of this phase, change C3, a **medium** change (section 17 has the full list): where the setting `orchestrator` is `kubernetes` (and only there), every server re-resolves, on an interval of 5 s, the names it already trusts, starting from the **recorded trust of its instance** (not from the list of active servers, so a server that is pending in a `server.add` keeps its addresses), **including its own id**; it resolves **per peer** and keeps the recorded addresses of a name that does not resolve (a pod that is being rescheduled must not stop the refresh for the others, `resolveCIDRs` returns an error for the whole request today, F16); it compares **sets** of addresses (the order of records changes nothing); it runs **once before the instances start** and under the lock of `ApplyTrust`, so that it does not race the leader's `server.add` and `server.remove`; it reloads, never restarts, the `pg_hba.conf` of the instances; and a starting server tells its peers to refresh at once (one internal notification) so that the window in which a rebuilt pod is refused everywhere is the time of one lookup and not an interval plus the DNS cache. **On every other deployment the behaviour does not change: the setting is off (0) unless `orchestrator` says `kubernetes`**, because a loop that widens the `hostssl ... cert` source list as DNS changes is a behaviour change for clusters whose names resolve to several or changing addresses. Without C3 a pod that is rebuilt breaks replication to and from it and the node connections of the sharding extension until an unrelated membership change happens (spike S1 shows it on the unchanged image; T1 shows the repair). The window with C3 is the pod's start plus the notification, and with the notification lost, the interval plus the cluster DNS cache (about a minute); `StandbySyncGrace` is 30 s (`ha.go:90`), after which a group commits without its standby, so the guide says that a pod restart can end a standby's synchrony, as phase 19 says of a package restart (P19D section 10). **If the owner does not accept C3 the design has no safe fallback**: a pod IP that never changes does not exist in Kubernetes, and a `pg_hba` network as wide as the pod CIDR is a change of the trust model that the owner would have to decide.

**K4. A pod is never deleted while its server holds data that no one else holds, unless a person says so.** The operator deletes a pod only (a) for a scale-down, after `drainServer` with `removeWhenDone` has finished and the server has left the cluster, (b) for an upgrade, when the run names that server's turn, (c) for a restart that a person approved in the resource. The chart's StatefulSet uses `OnDelete`, so that Kubernetes itself never replaces a pod because the template changed (section 14). Volume claims are never deleted by the chart or the operator (`persistentVolumeClaimRetentionPolicy` is `Retain` for both events). Test: T6 (scale down), T7 (upgrade), T23 (no test of the operator deletes a claim; each scenario ends by listing the claims).

**K5. The cluster is formed once, by one initiator, and never twice.** The initiator is the pod with ordinal 0 of an empty cluster, and the formation is recorded before the first call so that a lost status cannot lead to a second `initCluster` on another pod (section 13.4). A cluster that exists is never initialised again, and a server that was part of a cluster is never given another identity. Test: T4 (kill the operator at every step of the formation), T5 (the status object is deleted after the formation and the operator does not initialise again).

**K6. The formation secrets are the weakest point and are treated as such** (section 13): the setup token and the administrator's password are in Kubernetes Secrets that only the service account of the operator (or of the job) can read; no pod's environment holds them; the pin of a joining server is read through the Kubernetes API (an independent channel) and compared with the one read over REST; there is no `allowUnpinned` anywhere in the chart or the operator; the REST port has TLS from the start or the chart does not render. Test: T15 to T19 (the threat list of section 13.6, one test per row where a test is possible).

**K7. The operator is not on any path of the data or of a failover.** The pods carry no credential to the Kubernetes API (`automountServiceAccountToken: false`), no probe calls the operator, no pod waits for it at start or at stop, and every action it takes is a call to a pod or to the Kubernetes API that can be repeated. Test: T24 (delete the operator's Deployment during a write load and a pod kill: writes continue, a failover that was enabled proceeds, the pod that was deleted returns without help), T25 (kill the operator at each step of a scale-up, a scale-down and an upgrade: on restart it continues or reports, and no step is done twice with a different effect).

**K8. Nothing restarts a server or fails over by itself, and the operator never answers a human confirmation.** The operator restarts a pod only for the reasons in K4. A change of the resource that needs a restart (the image, the memory limit, the extra environment) is **staged**: it is recorded in the status as `RestartRequired` and carried out only when an administrator approves it. For a change of the version the approval is not one bit: the start request of phase 19's run carries what the administrator confirmed (that a backup exists and is restorable, the outage accepted for each group, the typed target version, a visibility gap, P19D P9, P11, P13), and **the operator passes those confirmations through unchanged from the resource and refuses to start while any is missing**; it never supplies one on a person's behalf. `spec.update.approve` is therefore an object that names the revision and holds those confirmations (16.2); there is no automatic mode in the first release (K-m). The chart restarts nothing: with `OnDelete` a `helm upgrade` changes the template and the pods keep running until a person deletes them (section 14). Test: T26 (a change of the memory limit does not restart a pod until it is approved), T35 (an approval with a missing confirmation is not started).

**K9. A pod gets the time it needs to stop, and the probes say only what is true.** `terminationGracePeriodSeconds` defaults to 180 s (F1: worst case about 135 s); the liveness probe's own grace has the same value; a `preStop` hook sleeps a few seconds so that the endpoint is out of the Services before the signal arrives. The liveness probe is `/healthz` and never `/readyz`, but `/healthz` is served only after `Resume` has returned (F4), so the **startup probe** carries the window: period 5 s, `timeoutSeconds: 5`, failure threshold 60 (300 s, more than the 2 minutes of `Resume` plus the start of the process), and the liveness probe starts after it. A recovery that is slower than the 2 minutes of `Resume` makes `kingresd` itself return an error and the container exit (F4), and the kubelet restarts it; **that is not avoided in this phase** (serving before the instance is up is a change of the start order of the control plane, C9, listed as an open technical point and not built here). A server whose instance the lease markers keep down after a fence does not wait in `Resume` (a lease-gated start returns at once, F22), so it answers `/healthz` and is `NotReady`. Test: T2 (stop and start of all pods: exit code 0, no crash recovery), T27 (a crash recovery shorter than 2 minutes is not restarted by anyone; a longer one is restarted by `kingresd`'s own exit, and the test records what happens and how long it takes).

**K10. The image and the resource say the same thing as the product.** The PostgreSQL major is part of the image tag and cannot change in place (the CRD marks `postgresMajor` immutable and the chart's template refuses a change of it on `helm upgrade`); a KingresDB version older than that of any running server is refused (no downgrade, F26). Test: T28.

**K11. Memory and CPU are those of the container.** The quota passed to `initCluster` and `joinCluster` is computed from the container's memory limit (section 12), and `kingresd` reads the container limit as the physical memory of the server (change C2). Test: T10.

**K12. The chart and the operator build the same pod.** Both generate the pod template of the StatefulSet from the same inputs; a golden test renders the chart for a set of values and the operator's builder for the equivalent resource and compares the two pod specs after removing the labels that name the manager. Test: T29.

**K13. Off means off.** The operator is a second chart; installing the cluster chart alone starts no controller, and a cluster made by the chart is never touched by an operator installed later unless a person adds the label `managed-by: kingres-operator` to it. The operator does nothing to a namespace that has no `KingresCluster`. Test: T30.

**K14. Every operation the operator makes in the cluster is in the audit log of `kingresd`** under its own account (section 13.3) and in the events and conditions of the resource. Test: T31.

## 6. Names, identity and addresses

For a cluster named `N` in the namespace `NS` (the release name for the chart, the resource name for the operator):

| Thing | Name | Notes |
|---|---|---|
| StatefulSet | `N` | pods `N-0` to `N-(servers-1)` |
| Headless Service | `kingres-hl` | `clusterIP: None`, `publishNotReadyAddresses: true` (P2); ports `rest` 8091, `internal` 8092, `pg` 5432 |
| Server id (`KINGRES_SERVER_HOST`) | `N-<i>.kingres-hl.NS.svc` | at most 63 characters; the id the catalog uses |
| REST address of a server | `N-<i>.kingres-hl.NS.svc:8091` | the `address` of `listServers`; the internal API is found at `:8092` (F3) |
| Client Service | `N-client` | port 5432 to the ready pods |
| Console and REST Service | `N-console` | port 8091 (TLS) to the ready pods |
| PodDisruptionBudget, NetworkPolicy | `N` | |
| Secrets, one per purpose | `N-admin-bootstrap` (the first administrator, read only by the formation Job), `N-operator` (the operator's account), `N-formation` (the formation key, section 13.2), `N-metrics` (the metrics token), `N-rest-tls` (the REST certificate, section 8.3) | made by the chart or the operator; never printed |
| ConfigMap | `N-ca` | the public CA certificate of the REST port, for clients and `kingres-cli` (`KINGRES_CA_FILE`) |

`<i>` is the ordinal. The id is built from the pod's own name by the downward API, so the pod template is the same for every pod:

```yaml
env:
  - name: POD_NAME
    valueFrom: { fieldRef: { fieldPath: metadata.name } }
  - name: POD_NAMESPACE
    valueFrom: { fieldRef: { fieldPath: metadata.namespace } }
  - name: KINGRES_SERVER_HOST
    value: "$(POD_NAME).kingres-hl.$(POD_NAMESPACE).svc"
  - name: KINGRES_LISTEN
    value: "0.0.0.0:8091"
  - name: KINGRES_INTERNAL_LISTEN
    value: "0.0.0.0:8092"
```

(Kubernetes expands `$(VAR)` in an `env` value from variables defined earlier in the same list.) The internal API port is the REST port plus one, as `kingresd` requires (F3); no value of the chart changes one without the other.

**What must stay stable.** The pod name (the StatefulSet guarantees it), the namespace, the name of the headless Service, and the volume claim of the pod (its data directory holds the server's key, certificate, instances, state and audit log). What may change: the pod's IP address (K3), the node it runs on, its image tag (an upgrade), its resource limits (a staged change). If a server's volume is lost the server is lost: its id is still in the catalog, `kingresd` treats it as dead, and the cluster is repaired by the failover and the rebuild of standbys; the pod itself cannot rejoin under the same id while the catalog holds it (F9: an id that already belongs to a member is refused), so the operator reports `ServerLost` and waits for a person to remove the dead server from the cluster (`removeServer`, after a hard `failoverServer` where it held a primary), after which it adds the pod as a new server (section 20).

## 7. The chart: objects

**One cluster per namespace.** The headless Service has a fixed name, `kingres-hl`, so that the server id (`<pod>.kingres-hl.<ns>.svc`) uses the release name once and not twice and leaves room within 63 characters (K2); the price is that **a namespace holds one KingresDB cluster**, which the guide already recommends for the trust boundary (Th3) and which the chart and the operator check (a second cluster in a namespace is `Blocked`). The name of a StatefulSet is also limited by Kubernetes itself (the `controller-revision-hash` label), so the release name is kept short by the same rule.

There are two charts, both under `kingres/deploy/helm/`:

- `kingres-cluster`: a KingresDB cluster. `managedBy: chart` (the default) renders everything below and a formation Job; `managedBy: operator` renders only a `KingresCluster` resource and the Secrets it refers to (the operator makes the rest).
- `kingres-operator`: the CRD, the Deployment of the operator, its service account and RBAC (part 2).

The image repositories and the chart repositories on Docker Hub are separate (section 18, P9): `kingres/kingres` (the server image, existing), `kingres/operator` (the operator image), `kingres/kingres-cluster` and `kingres/kingres-operator` (the charts).

Objects of `kingres-cluster` with `managedBy: chart`:

1. **ServiceAccount** `N` with `automountServiceAccountToken: false` (K7), and a second one for the formation Job, which is a hook resource with the Job's delete policy (section 13.5).
2. **StatefulSet** `N`: `replicas` from `servers`; `serviceName: kingres-hl`; `podManagementPolicy: Parallel` (section 14, R1); `updateStrategy: OnDelete` (R2); `persistentVolumeClaimRetentionPolicy: { whenDeleted: Retain, whenScaled: Retain }`; `revisionHistoryLimit: 3`; one volume claim template `data` (section 9).
3. **Headless Service** `kingres-hl`, **client Service** `N-client`, **console Service** `N-console` (section 10).
4. **PodDisruptionBudget** `N` with `maxUnavailable: 1` and `unhealthyPodEvictionPolicy: IfHealthyBudget` where the cluster has the field (P8). The operator raises the budget to 0 while the cluster is not healthy (section 16.4).
5. **NetworkPolicy** `N` (section 10), on by default.
6. **Secrets**, one per purpose (13.3): `N-admin-bootstrap`, `N-operator`, `N-formation`, `N-metrics`. The production way, and the one GitOps tools need, is that the user creates them (`auth.existingSecret` names a prefix), so that Helm never sees the values. `auth.generate` exists **for trials only**: it makes the values on `helm install` with `lookup` and the annotation `helm.sh/resource-policy: keep`, and **it breaks upgrades under `helm template`, `--dry-run` and renderers such as Argo CD, which cannot `lookup` and would make new values that match nothing in the cluster** (the operator's password would then not sign in, and only the human administrator could repair it). The chart therefore refuses to render with `auth.generate` when it cannot `lookup` (a dry run) and when the release exists but a secret is not found, and its notes say that the generated values are stored in Helm's release Secret.
7. **The REST certificate** (section 8.3): a cert-manager `Certificate` when `tls.certManager.enabled`, otherwise the user's Secret `tls.existingSecret`; with neither, the chart does not render (K6: no plain HTTP).
8. **Formation Job**, a Helm hook (`post-install` and `post-upgrade`, section 13.5).
9. **ServiceMonitor**, only when `metrics.serviceMonitor.enabled` is set and the Prometheus CRD exists; off by default. It scrapes `/metrics` with the token of `N-metrics` (`KINGRES_METRICS_TOKEN`, a secret setting, `config.go`). The chart depends on no CRD it does not own.
10. **ConfigMap** `N-ca` with the CA certificate of the REST certificate.
11. **NOTES.txt**: where the first administrator's name is, where the CA is, how to reach the console with `kubectl port-forward`, and what the chart alone cannot do (section 14).

**Values.** The first version; every default is the safe one; `*` marks a value without a default.

| Value | Default | Meaning |
|---|---|---|
| `servers` | 3 | pods; 1 is for a trial (no standby); 2 is refused without `acceptTwoServers: true` (two servers cannot survive the loss of one, [ADR 0021](../adr/0021-failover-in-kingresd.md)) |
| `postgresMajor` | 18 | 18 or 19; picks the image tag `<version>-pg<major>`; immutable after the install |
| `image.repository`, `image.tag`, `image.digest`, `image.pullPolicy`, `imagePullSecrets` | `kingres/kingres`, the chart's `appVersion` plus `-pg<major>`, none, `IfNotPresent`, none | a digest, when given, replaces the tag; a mutable tag such as `latest-pg18` is refused unless `image.allowMutableTag` is set |
| `resources.memory` * | none | the container limit and request (equal: Guaranteed memory); the quota is derived from it (section 12) |
| `resources.cpu` | request `1`, no limit | a CPU limit throttles PostgreSQL; none by default |
| `storage.size` *, `storage.className`, `storage.accessModes` | none, the cluster default, `ReadWriteOnce` | section 9 |
| `replication.standbysPerGroup`, `initial.durability`, `initial.sharding`, `initial.ledger`, `initial.autoFailover`, `initial.clusterName` | 1, `sync`, true, true, false (K-i), the release name | applied **once** at the formation (`initCluster`'s `defaultReplicaCount`, `defaultDurability` and `features`, then at most one `updateClusterSettings`); never applied again |
| `initial.caKeyEscrow` | true (K-n) | switches the CA key escrow on once at the formation (13.1 step 6); `false` leaves the status warning `CaKeyNotEscrowed` and the guide's instruction to copy the key off the cluster |
| `initial.networkRules` | none | rules for the network access page, applied once after the formation with `replaceNetworkAccess`, so that the clients named there can connect (the default rules admit only loopback, `init.go` `defaultRules`); later changes are the console's |
| `auth.existingSecret`, `auth.generate` | none, false | section 13 |
| `tls.certManager.enabled`, `tls.certManager.issuerRef`, `tls.existingSecret` | false, none, none | section 8.3 |
| `scheduling.antiAffinity`, `scheduling.topologySpread`, `nodeSelector`, `tolerations`, `priorityClassName` | `preferred`, zone spread `ScheduleAnyway`, none | `required` is what production should use; it is not the default because it makes a one-node test cluster impossible |
| `podSecurity.*` | the settings of section 8.4 | not weakened by a value except `seccompProfile` |
| `service.client.type`, `service.console.type`, annotations, `loadBalancerSourceRanges`, `externalTrafficPolicy` | `ClusterIP` | K-e |
| `networkPolicy.enabled`, `networkPolicy.clientSelectors`, `networkPolicy.consoleSelectors` | true, none, none | section 10 |
| `terminationGracePeriodSeconds` | 180 | K9 |
| `shm.sizeLimit` | a share of the memory limit (section 8.5) | |
| `extraEnv` | none | only `KINGRES_*` names the chart does not set; `KINGRES_ALLOW_REMOTE_SETUP`, `KINGRES_TLS_*`, `KINGRES_SERVER_HOST`, `KINGRES_LISTEN`, `KINGRES_INTERNAL_LISTEN`, `KINGRES_DATA_DIR`, `KINGRES_PG_*` and `KINGRES_SETUP_*` are refused by the template |

## 8. The pod: containers, probes, stop, security

### 8.1 Containers

| Container | Image | What it does |
|---|---|---|
| init `seed-setup-token` | the same image as the server | Runs as uid 10001. Mounts the data volume and the Secret `N-formation` (read-only, at `/run/formation`). If `node-state.json` does not exist or says `uninitialized`, it writes `setup-token` (mode 0600, replacing the file atomically) with the token of this server (section 13.2); otherwise it leaves the volume alone. It prints nothing. The main container does not mount the Secret |
| main `kingresd` | `kingres/kingres:<version>-pg<major>` | The image's own entry point (`tini`, then `kingres-entrypoint`, F1) with no arguments; every setting is an environment variable. The image's `ENV` stays (`KINGRES_DATA_DIR=/var/lib/kingres`, `KINGRES_PG_BIN_DIR`, `KINGRES_LOG_FORMAT=json`, `KINGRES_PG_LISTEN=0.0.0.0`, `KINGRES_PG_PORT=5432`) |

There is no sidecar. The operator and the formation Job reach `kingresd` only through its REST port.

The chart sets, besides the identity and the ports of section 6: `KINGRES_TLS_CERT_FILE` and `KINGRES_TLS_KEY_FILE` (section 8.3), `KINGRES_ALLOW_REMOTE_SETUP=true` (the image's value, needed because the formation calls come from another pod while the server is uninitialized; the chart's NetworkPolicy and the setup token are what guard it, section 13.6), `KINGRES_STANDBY_PORT_BASE=6432` and `KINGRES_STANDBY_PORT_END=6531` (so that the NetworkPolicy can name the range, section 10), `KINGRES_METRICS_TOKEN` from `N-metrics` (only when metrics are on; this is the one Secret value that reaches a pod's environment, and it is a token that can only read metrics), and `KINGRES_CLIENT_LISTEN` only when `clientEntryPoint.enabled` (off by default, F22, K-e).

### 8.2 Probes

| Probe | Request | Values | Why |
|---|---|---|---|
| startup | `GET https://:8091/api/v1/healthz` | period 5 s, timeout 5 s, failure threshold 60 (300 s) | `/healthz` is served only after `Resume` returned (F4: up to 2 minutes); the liveness probe starts only when this one has succeeded, so the window of a slow start is carried here and not by liveness |
| liveness | `GET https://:8091/api/v1/healthz` | period 10 s, timeout 5 s, failure threshold 6, its own grace as the pod's (K9) | `/healthz` answers 200 while `kingresd` serves (F4). It never looks at PostgreSQL: a server whose instance the lease markers keep down after a fence (F22) must not be killed, because a kill of the container is a hard stop of every instance on the server |
| readiness | `GET https://:8091/api/v1/readyz` | period 5 s, timeout 5 s, failure threshold 3 | Out of the client Services while the local instance is unreachable (F4). It stays in the headless Service (`publishNotReadyAddresses`, P2) so that the other servers can still reach it |

The kubelet's HTTPS probes do not verify the certificate (P7). **What a not-ready pod means.** A server whose primary instance has failed over to another server answers 503 on `/readyz` (F22) and is out of the client Service, which is right (nothing on its port 5432 would answer); the PodDisruptionBudget counts it as unavailable, which is also right (a voluntary eviction of another pod should wait). The operator does not read `NotReady` as `dead`: it reads the servers' own state from REST (`listServers`, `getReplicationTopology`).

The image's own `HEALTHCHECK` (F4) is ignored by Kubernetes and reads plain HTTP; it stays as it is for Docker users (an optional change C6 makes it ask over TLS when the server has a certificate).

### 8.3 TLS on the REST port

K6: the chart does not publish the REST port without TLS. The pod mounts the Secret `N-rest-tls` (`tls.crt`, `tls.key`, read-only, mode 0440 with the pod's `fsGroup`) at `/etc/kingres/rest-tls` and sets `KINGRES_TLS_CERT_FILE` and `KINGRES_TLS_KEY_FILE`; `kingresd` then serves HTTPS and warns about nothing (`cmd/kingresd/main.go:662-673`; `config.go:498` requires both or neither). Where the certificate comes from:

1. **cert-manager** (`tls.certManager.enabled`): the chart renders one `Certificate` with the names `localhost` (so that `kubectl port-forward` with `KINGRES_CA_FILE` verifies), `*.kingres-hl.NS.svc`, `kingres-hl.NS.svc`, `N-console`, `N-console.NS` and `N-console.NS.svc`, plus `tls.extraDnsNames` (the name of a load balancer, the cluster domain forms); the issuer is the user's.
2. **A Secret the user provides** (`tls.existingSecret`).
3. **The operator's own CA** (part 2, the default there): the operator makes a CA and the leaf certificate, stores them in `N-rest-tls` and `N-ca`, and renews the leaf. No dependency on cert-manager.

**One certificate for the cluster, not one per pod, and why that is accepted.** A StatefulSet's pod template cannot name a different Secret for each ordinal, and a per-pod certificate would need either a per-pod issuing driver (cert-manager's CSI driver can; P10) or an operator that creates the pods itself. A shared REST key means that whoever controls one pod can present the REST identity of any other pod to a client. In the product's own model every server of a cluster is fully trusted by every other (F15, design D3): a compromised server can already act as any role on all of them. The REST certificate adds no trust that the internal certificates do not already grant, and the tradeoff is written in the guide. A deployment that wants per-pod certificates uses the CSI driver and the template value `tls.perPod.csi` (a later increment).

**Rotation.** `kingresd` loads the files once, at start (`srv.ServeTLS(ln, certFile, keyFile)`, `main.go:663`; Go's `net/http` reads them when `ServeTLS` is called; no `SIGHUP` handler exists, searched) **[Needs verification, T14]**. A renewed Secret therefore takes effect only at a restart of `kingresd`, which restarts the pod's instances. Change C7 makes `kingresd` read the certificate through `tls.Config.GetCertificate` and look at the files' modification time once a minute, additive and with no restart. Until C7 is built the certificate's lifetime is chosen long enough (the operator's CA mode and the cert-manager value default to 2 years with renewal at one third remaining, so the renewal falls in a planned update) and a renewal is a staged change that needs approval (K8).

### 8.4 Security context

Pod: `runAsNonRoot: true`, `runAsUser: 10001`, `runAsGroup: 10001`, `fsGroup: 10001`, `fsGroupChangePolicy: OnRootMismatch` (the default policy rewrites the modes of every existing file to group-writable, which turns a PostgreSQL data directory into a mode that PostgreSQL refuses at start, and re-owns a large volume at every start; `OnRootMismatch` protects only after the first mount, and a driver that applies `fsGroup` its own way, or a restored volume, can still hit it: T12 and the guide list it as a failure with its cause), `seccompProfile: RuntimeDefault`, `automountServiceAccountToken: false`, `hostNetwork`, `hostPID`, `hostIPC` false, `enableServiceLinks: false`. Container: `allowPrivilegeEscalation: false`, `readOnlyRootFilesystem: true`, `capabilities: { drop: [ALL] }`, `privileged: false`. These are the settings of the compose file (F5) and of the packaged unit (F8). The pod meets the Kubernetes Pod Security Standard "restricted" **[Needs verification, T11]**, so that it can run in a namespace that enforces it.

Volumes: the data volume at `/var/lib/kingres`; an `emptyDir` at `/tmp` (the compose file uses a tmpfs, F5); an in-memory `emptyDir` at `/dev/shm` (section 8.5); the REST certificate Secret, read-only. Nothing else is writable.

The image runs as the fixed uid 10001 (F2). A platform that assigns another uid to every pod (OpenShift's default constraint) is not supported in the first version; the chart's `podSecurity.runAsUser` is not offered for this reason.

### 8.5 Shared memory and temporary files

A container's `/dev/shm` is 64 MiB by default (P5), and PostgreSQL's parallel queries put their dynamic shared memory there. The chart mounts an in-memory `emptyDir` on `/dev/shm` with a `sizeLimit` of `shm.sizeLimit` (default the smaller of 1 GiB and one eighth of the memory limit). **The space is charged to the container's memory limit** (P5), so the quota computation of section 12 leaves room for it. Test T9 runs a parallel hash join that needs more than 64 MiB and checks that it succeeds. The shared buffers use an anonymous mapping and not `/dev/shm` (`shared_memory_type` is `mmap` by default, **[Needs verification, T9]**). Huge pages are not requested (the parameter stays refused on the Configuration page, phase 20).

## 9. Storage

One volume claim per pod, `data`, mounted at `/var/lib/kingres`. It holds everything the server is (F2, `control-plane/README.md` "Data directory layout"): the state, the setup token, the certificates, the audit log, the ledger keys, and **every instance of the server** (`instances/<id>/pgdata`: its own primary and the standbys it hosts). That is why the claim has to be sized for `(1 + standbys per group)` copies of a group's data on average, with the headroom for WAL, logs, a base backup in progress and a rebuild of a standby (which copies a whole group).

- `storage.size` has no default: a database that fills its volume stops, and a guess is worse than a question. The chart's notes give the rule `size >= (1 + standbysPerGroup) x data per group x 1.3`, and the console already shows the disk usage of each server and alerts on it (`internal/monitor/runner.go:90-91`).
- `ReadWriteOnce` block storage with `fsGroup` support is what the design is written for. A volume that ignores `fsGroup` (some NFS, SMB and CSI drivers) leaves the data directory owned by another uid and the server does not start (F2); the chart cannot fix that without root and says so. NFS for a data directory is unsupported (PostgreSQL's own advice). **[Needs verification, T12]** on kind's default provisioner (a host path created world-writable) and on at least one block-storage class.
- **Network storage and local storage have different failure behaviour, and the guide says so.** With network block storage a pod that is rescheduled on another node reattaches the same volume: the same server comes back, and the cluster only had a short outage of its instances. With node-local storage the pod is bound to its node; when the node is lost the server is lost and the cluster repairs itself by failover and by rebuilding standbys elsewhere, then the server is removed and a new one added (section 20).
- `persistentVolumeClaimRetentionPolicy` is `Retain` for `whenDeleted` and `whenScaled` (K4): deleting the release, the resource or a pod never deletes data. Volumes of removed servers remain; the operator lists them in the status (`orphanedVolumes`) and a person deletes them. A volume of a server that left the cluster holds a node that reset itself to `uninitialized` (F18) and can be reused by a later scale-up, which gets a new token from the init container (section 13.2).
- **Volume expansion** is not automated in the first version. The guide gives the procedure (raise the claim's request, which needs a storage class that allows expansion; then replace the StatefulSet with `--cascade=orphan` so that the pods keep running; **[Needs verification, T12]**). The operator takes it over in a later increment (section 23).
- **The volume holds secrets, and the CA key may be on only one of them (F33).** A data volume holds the server's TLS key, the service credentials, the ledger keys and, on the server that created the cluster, `pki/ca.key`. Whoever may create a pod in the namespace can mount a claim, and a CSI snapshot copies it; the namespace is the trust boundary (Th3, Th21). **Without the CA key escrow, losing the claim of the server that holds the key, or a change of the manager leader, leaves a cluster that cannot add a server or renew a certificate, and a year after the last renewal its internal TLS stops.** The formation therefore switches the escrow on once when the owner decides so (K-n, 13.1 step 6); when it is off, the guide tells the person to copy `pki/ca.key` and `pki/revoked.json` off the cluster (a Kubernetes Secret in another namespace or a vault) and says what happens if they do not.
- **A snapshot of the volumes is not a backup of the cluster.** A cluster is several groups and there is no global snapshot ([guide/limitations.md](../guide/limitations.md)); phase 22 owns backup. The notes of the chart say it.
- A separate WAL volume (the WAL directory of phase 20, decision M10) would be a second volume claim template mounted at the fixed WAL root of [ADR 0051](../adr/0051-the-wal-of-a-server-lives-below-one-fixed-root-and-the-service-gets-no-new-access.md) (`/var/lib/kingres/wal`, which supersedes ADR 0050); the pod needs no capability for it, because the claim's `fsGroup` ownership applies. This phase leaves the second claim to phase 20's build and records the interplay as an open point (section 24, technical points).

## 10. Services, ports and the network

**Ports** of a pod (declared as named container ports for documentation; Kubernetes does not need them to route):

| Port | Name | Who connects | Notes |
|---|---|---|---|
| 8091/TCP | `rest` | the operator or the formation Job, people and tools that use the console, `kingres-cli`, the kubelet's probes | HTTPS (K6). Sessions are per server (F23) |
| 8092/TCP | `internal` | the other servers of the same cluster | mutual TLS with the cluster's own CA; never published by a Service to anything but peers (a headless Service carries the port only so that the name resolves) |
| 5432/TCP | `pg` | clients, and the other servers (the sharding extension's node connections, standby replication) | the instance of this server's own group; certificate rules for peers first, then the managed network rules for clients (F16) |
| 6432 to 6531/TCP | none | the other servers | the standby instances hosted on this server; **after a promotion the promoted standby is a group's primary at this port and every server connects to it** (F20); the range is fixed by `KINGRES_STANDBY_PORT_BASE` and `KINGRES_STANDBY_PORT_END`, so a NetworkPolicy can name it (P8: `endPort`). A server hosts about `standbysPerGroup` of them (at most a few more after failures), so 100 ports are far more than are used |

**Services.**

- `kingres-hl` (headless): the DNS names of the servers; `publishNotReadyAddresses: true`; ports `rest`, `internal`, `pg`. It is what the servers use; clients do not.
- `N-client` (ClusterIP by default): port 5432 of the **ready** pods. A client lands on any server's own primary instance, and the sharding extension routes the statement to the groups that hold its rows. With the instance of a server fenced after a failover the pod is not ready and the Service skips it (F22, section 8.2). A client's connection to a primary that fails over is closed, as with any failover (the same as a failover for a client in [control-plane/README.md](../../control-plane/README.md), "The client entry point"). `clientEntryPoint.enabled` switches the optional entry point on (`client-listen` on a second port, e.g. 6431, as a second port of `N-client`): it forwards to the next server's entry point when the local group's lease is not held, at the price that **the TLS name is the one of the instance that answers** (clients must use `verify-ca` and not `verify-full`) and that address rules of the network access page see the proxy's address (F22). Off by default, because it changes what address rules mean.
- `N-console` (ClusterIP by default): port 8091 of the ready pods, HTTPS, for the console and REST. A session lives on one server (F23): the console works through a Service because a browser keeps its connection and cookies to the server it signed in on only as long as it keeps hitting that server; `sessionAffinity: ClientIP` is set on this Service for that reason (**[Needs verification, T16]**: if the console is unusable behind a round-robin Service without affinity). A load balancer in front must also keep a client on one server (the guide says so). **`externalTrafficPolicy` of the console Service defaults to `Local`** when its type is `LoadBalancer` or `NodePort`: with `Cluster` the client address that the login and setup rate limits see (`guard.go:212`, `auth.AddressKey`) is a node's address, and one attacker's failed logins would lock out every external client.
- K-e: reaching the cluster from outside the cluster is the Service `type` of `N-client` and `N-console` (`LoadBalancer` or `NodePort`) with `loadBalancerSourceRanges`; the chart creates no Ingress or Gateway object. The PostgreSQL protocol is not HTTP, and the console behind an Ingress needs TLS passthrough or re-encryption and affinity; the guide shows examples and nothing more in the first version.

**NetworkPolicy** `N` (on by default; the cluster needs a CNI that enforces it, which the notes say; a CNI that does not makes the policy a no-op, **[Needs verification, T11]**). Ingress to the pods of the cluster:

| From | To ports | Why |
|---|---|---|
| the pods of the same cluster (a label selector on the cluster name) | 8092, 5432, 6432-6531 (and 8091) | the servers among themselves (F15, F20) |
| the namespace and pod selectors in `networkPolicy.consoleSelectors`, always including the operator's pods and the formation Job's pods | 8091 | the console, REST, the operator |
| the selectors in `networkPolicy.clientSelectors` | 5432 (and 6431 with the entry point) | clients |
| the node (probes) | 8091 | a NetworkPolicy has no peer for a node; the common CNIs allow the kubelet's probes (P7), and T11 verifies it on the CNI used |

There is **no egress policy by default**: the ledger's anchoring to S3, the metrics and a future repository of phase 22 need egress, and an egress policy that is wrong breaks them silently. `networkPolicy.egress` lets a person write one; the notes show the minimum (DNS and the peers).

The internal port 8092 and the instances' ports are reachable only from the cluster's own pods (a person who can create a pod with the cluster's labels in the namespace can reach them: the namespace is the trust boundary, section 13.6, T8). A cluster is installed in a namespace of its own.

## 11. Several instances in one pod

A server runs one primary on port 5432 and, for every group that places a standby on it, one standby instance on the next free port from 6432 (F3). So a pod holds, on average, `1 + standbysPerGroup` instances, and more after a failover (a promoted standby stays on its standby port and the old primary comes back as a standby of another group's ring, "The old primary after a failover", `control-plane/README.md`).

**Consequences, and how the design answers each.**

- **Ports and Services.** The ports of standbys are dynamic inside a range; they are not Service ports and they are never published outside the pod network: the NetworkPolicy opens the range to peers only, and nothing a client uses (the Services) names it (section 10). A client never needs a standby port: the sharding extension routes between groups, and the optional entry point reaches a local standby at loopback (F22).
- **CPU and memory.** The instances of one pod share the one container limit (section 12): the primary and its standbys are separate PostgreSQL postmasters, each with its own shared buffers, workers and backends. The memory computation counts instances (section 12), and the cluster's replica count is the multiplier. A pod has to be sized for the **worst case after failures**, when it hosts more primaries than usual; the guide gives the rule.
- **Disk.** One volume holds them all (section 9): its size counts the instances.
- **Why one pod is one server.** Section 4. A standby of group G on a pod of another group is the point of the placement ring ([control-plane/README.md](../../control-plane/README.md), "Standbys"): the loss of a pod loses one primary and leaves its standbys on other pods.
- **Anti-affinity** matters more than usual: two pods on one node make a node loss a double loss. `scheduling.antiAffinity` is `preferred` by default and `required` for production (section 7).
- **One pod's resources are not per instance.** The chart has no per-instance resources (there is nothing in Kubernetes to attach them to): the knobs of PostgreSQL are the memory quota and phase 20's profiles, which `kingresd` applies per instance.

## 12. Memory and CPU

**What `kingresd` does today (F24, F25).** It reads `MemTotal` of `/proc/meminfo` as the physical memory of the server, which is the node's memory inside a container; it reads no cgroup file. The memory quota is a number given at `initCluster` (at least 512 MB), at `joinCluster` (default 1024 MB when the request gives none) or later by `PATCH /this-server/settings`, and `shared_buffers` of **each instance** is a quarter of it. The check "the quota does not exceed the machine" compares with the node's memory. Under a container limit all three are wrong: a quota of 64 GiB is accepted in an 8 GiB container, the monitor's percentage of available memory is of the node, and the phase 20 ceiling (50 percent of the physical memory, ADR 0049) would be 50 percent of the node.

**Change C2 (kingresd).** `serverinfo.Resources` reads the memory limit of the process's cgroup **and of every ancestor and takes the smallest** (a pod-level limit with no container limit, nested cgroup v1 hierarchies, `docker run -m` on a host without a cgroup namespace; cgroup v2 `memory.max`, cgroup v1 `memory.limit_in_bytes`, ignoring "max" and values above the node's `MemTotal`) and reports `memory.totalBytes` as the smaller of `MemTotal` and the limit, with an additive field `memory.limitBytes` (and `memory.source`: `host` or `cgroup`) so that the console can say which it is; `used` is the cgroup's `memory.current` minus its inactive file cache when the limit applies. Everything that asks "how much memory has this server" (the check of `exceeds_memory`, the monitor, phase 20's calculator and hostcheck) takes that one function. `runtime.NumCPU()` stays for the display of cores, and a `cpu.max` quota is reported as `cpu.limitCores`. It is additive in the contract (section 17) and changes nothing outside a cgroup with a limit. **Dependency:** phase 20's calculator and ADR 0049 must use the same function; the build orders of the two phases meet here (section 23).

**What the chart and the operator compute.** The container limit `L` (MiB) is `resources.memory`. The quota passed to `initCluster` and `joinCluster` is

```
quota = floor( L x 0.5 / (1 + standbysPerGroup) )   (at least 512)
```

Reasoning, to be checked by the measurements of section 22 (S3): the shared buffers of all instances of a pod are `(1 + standbysPerGroup) x quota / 4 = L / 8` with this quota (for the usual count of instances), 12.5 percent of the limit. The rest of the limit is for the backends' private memory (`work_mem` times connections, maintenance work), the page cache that the container is charged for, `/dev/shm` (section 8.5), `kingresd` and the lease watchdog (a few tens of MiB), and the headroom for the worst case after a failover, when the pod hosts more instances than usual. The first version is conservative on purpose and phase 20's memory advice raises it with its own calculator and profiles (it operates on the quota through `PATCH /this-server/settings` and applies it at a restart an administrator starts, phase 20 rule on staged changes). The chart refuses `resources.memory` below `1 GiB x (1 + standbysPerGroup)` (2 GiB for the default count of one standby, which gives the smallest quota the setup accepts, 512 MiB), and recommends at least 8 GiB for production.

**Requests and limits.** Memory request equals the limit (Kubernetes QoS class Guaranteed for memory when the CPU request equals its limit; with a CPU request and no CPU limit the pod is Burstable, which is accepted: a PostgreSQL that is throttled by a CPU limit is worse than one that bursts). Equal memory request and limit keep the pod out of the node's first evictions and make the container limit the number that everything above is computed from. CPU: a request, no limit by default (`resources.cpu`); `GOMAXPROCS` of `kingresd` follows a CPU limit if one is set (P6).

**OOM.** A container that exceeds its limit is killed by the kernel; with cgroup v2 as a group (P6), a hard stop of all instances (crash recovery at the next start). This is the failure mode the quota computation exists to avoid, and the failure table lists it (section 20). `OOMScoreAdjust=-100` of the packaged unit (F8) has no counterpart in a pod (the kubelet sets the score by QoS class).

**Changing the limit.** A change of the memory limit is a staged change (K8): the pod's template changes, the pods keep running, the status says `RestartRequired`, and the restart is the rolling restart of section 15 when it is approved. The quota is then recomputed and applied by `updateThisServerSettings` (`PATCH /this-server/settings`, `kingres_admin`, which applies at the restart of the instances; it is on the operator's table 16.6 as the one exception to K1 that touches a setting, for the memory quota derived from the container limit and nothing else), so the order is: raise the limit first, then the quota; for a lowering, the quota first (a second staged step). **A server that is added gets `max(its own, the leader's quota)`** (`membership/add.go:244`) because `addServer` has no memory field (`AddServerRequest`), so after a scale-up the operator reads the new server's settings (`getThisServerSettings`) and sets the computed quota with one PATCH when it differs. The operator does this in order; with the chart alone it is in the guide. Note that the monitor's memory percentage changes meaning under C2 (it is of the container, `memory.current` minus inactive file cache, and not `MemTotal - MemAvailable`), and that existing stored quotas are never refused by the new check (it applies to a PATCH only, `localsettings.go:318`); a host process with `MemoryMax` or `docker run -m` is affected like a pod.

## 13. Forming the cluster (security-critical)

Today a cluster is formed by a person (F11, F12, F17): read the setup token of each new server with `docker exec`, call `initCluster` on one, then `addServer` (with the new server's token and a pin) or `joinCluster` for each of the others. In Kubernetes nobody is there to do it, and the three things a person supplies are exactly the three things an attacker wants: the setup token, the administrator's password, the pin. This section designs each, with a threat list (13.6).

### 13.1 The procedure

One procedure, written once as a Go package (`formation`, standard library only, section 18), run **by the chart's formation Job** (one shot) or **by the operator** (as part of its reconcile). It is idempotent: every step looks at the state first.

1. **Wait** until the pods exist, are owned by the StatefulSet (check the pod's `ownerReferences` against the StatefulSet's uid: Th13), and answer `GET /api/v1/setup/state` on their REST port over HTTPS, verified against the CA of `N-ca` and the server's name. An uninitialized server is ready (F4), so readiness does not block this.
2. **Read the state of every pod.** The four cases decide everything (K5):
   - all pods `uninitialized`, no formation record: form a new cluster (steps 3 to 7);
   - some pods `clustered` and all report the same `clusterId` (and the record, if there is one, agrees): **adopt**; join only the pods that are `uninitialized` (steps 5 and 6) and never initialise;
   - all pods `uninitialized` and a formation record exists: **decided by the record's phase**. `Initiating`, the recorded initiator is pod 0, pod 0 is `uninitialized` and has no `setupTask` running or done: **resume**, call `initCluster` on pod 0 again (the record was made and the call never arrived or was refused with nothing done; the token is still valid, F11; this is the state a kill between the record and the call leaves, T4). `Initialised` or `Complete`: **stop** with the condition `FormationRecordedButPodsEmpty` (the volumes were replaced or the data was lost; the formation is not repeated by itself; a person who really wants a new cluster deletes the record, section 13.4);
   - pods that report different `clusterId`s, or a `standalone` node: **stop** with `ClusterIdentityConflict`. Nothing is changed.
3. **Initiate.** The initiator is ordinal 0 (K5). Create the formation record (13.4) with `phase: Initiating` by a create that fails if it exists; then `POST /setup/init-cluster` to pod 0 with its setup token (13.2), `clusterName`, the administrator from `N-admin-bootstrap`, `dataPaths.dataDirectory: /var/lib/kingres`, `memoryQuota` from the memory limit (section 12), `features`, `defaultReplicaCount` and `defaultDurability` from `initial`. Follow `setupTask` in `GET /setup/state` until it is `done` (a task that ends `failed` leaves the node uninitialized with its token valid: F11, `openapi.yaml:266`; the procedure calls `initCluster` again, which the code supports, `README.md` "Recovering from an interrupted setup", and gives up after a set number of failures with the condition `FormationFailed` and the task's own error).
4. **Make the operator's account** (13.3): sign in as the administrator on pod 0 and create the role of the operator with the cluster role `kingres_admin` (K-h); from here on every call is made as that account.
5. **Add each other pod, one at a time, in ordinal order**, with `addServer` on pod 0 (a follower would forward it to the leader):
   1. derive the pod's setup token (13.2);
   2. read the pin twice and **compare**: (A) the line `internal API bootstrap certificate` with `sha256` in the log of the pod, read through the Kubernetes API (`pods/log`: a channel that does not pass through the pod network and that nothing but `kingresd` of that pod can write, F13); (B) `internalFingerprint` of `GET /setup/state` over the REST port with the setup token (F13: given only to a holder of the token). If either is missing, or they differ, **stop** with `PinMismatch` and do nothing else (K6): there is no `allowUnpinned` and no fallback to one channel. **A carries the weight**: B is authenticated only by the REST certificate, whose key every pod holds (Th6), so a compromised pod could answer B, but it cannot write another pod's log. The line is found by parsing the JSON log lines of the container's current log for the message `internal API bootstrap certificate` and taking its `sha256` (the first such line; the second message, `bootstrap certificate of the internal API`, which is logged at the first handshake, is ignored, `cmd/kingresd/internal.go:80-96`); a server that is `Joining()` does not log it. The bootstrap certificate is kept in `pki/` on the volume, so its fingerprint is the same after a restart (failure 13 depends on that);
   3. `POST /servers` with `{ "address": "<id>:8091", "setupToken": "<token>", "expectedFingerprint": "<pin>" }` and the header `X-Kingres-Pin-Sha256` with the same value (F12);
   4. follow the task `server.add` until it is done (the new server is listed as `pendingRebalance`, then `live`, F12/F17).
6. **Apply `initial` once**: `replaceNetworkAccess` with `initial.networkRules` and, if `initial.autoFailover` is true, `updateClusterSettings` (K-i), each recorded in the record as done so that no later reconcile applies them again (they are initial values; the console owns them afterwards), and, **when `initial.caKeyEscrow` is true (the default, if the owner accepts K-n), `setCaEscrow` with `{"enabled": true}`** (`kingres_admin`), checked with `getCaEscrow` until every recipient holds the newest copy (`complete`) before the record is `Complete`. With the value false the status keeps the warning condition `CaKeyNotEscrowed` and the guide says what to copy off the cluster (F33): the cluster cannot add or replace a server, nor renew certificates, once the one volume that holds `pki/ca.key` or the manager leader is lost, and its internal TLS stops at the first expiry.
7. **Complete** the record (`phase: Complete`, with the cluster id). The setup tokens do not need deleting: a clustered server removed its token (F6, F18), and a token is a function of the formation key and a server id, so it cannot be used for anything else.

A server that is added later (a scale-up, or a pod that reset itself) takes steps 5 and 6 only. **A pod that is `uninitialized`, empty and not in the catalog is restarted to re-seed its token** when the formation needs it (a server that left the cluster resets itself and gets a *new random* token that nobody knows, F18; restarting it lets the init container seed the derived token again, section 13.2). This is the only restart the operator may do on its own besides those of K4, and it touches an empty server.

### 13.2 The setup token: seeded, derived, never read from a pod

`kingresd` makes the token itself and accepts an existing file of at least 32 characters (F6), and it keeps the token across restarts (`test-compose.sh:284`, "kingres-3 still has the same setup token"). The chart uses exactly that:

- The Secret `N-formation` holds a **formation key**: 32 random bytes (as at least 43 characters of base64). It is made once. It is readable by the service account of the Job or the operator and by the **init container** of each pod (a volume of the pod, not visible to the `kingresd` container).
- The token of a server is `hex( SHA-256( "kingres-setup-token/1" 0x00 key 0x00 server-id ) )` (64 hexadecimal characters). The init container computes it with `sha256sum` and writes it to `/var/lib/kingres/setup-token` with mode 0600 **only if** the node is uninitialized or has no state yet (13.1, 8.1); the Job and the operator compute it with the same function in Go. A test compares the two implementations on fixed vectors (T15).
- Why this and not the alternatives: reading the token from the pod needs `pods/exec` for the operator, a privilege that is worse than a Secret (it is a shell in every pod); a Secret per pod makes N objects that the StatefulSet's template cannot name per ordinal; a new `kingresd` setting that takes the token from a file (change C4, optional, listed in section 17) would remove the shell script of the init container and is the cleaner end state. The design does not need C4: the behaviour it relies on (a token file of 32 or more characters is kept) is frozen by a new test in `internal/setup` (T15) so that a later change of `kingresd` cannot silently break the chart.
- The token is valid only on its own server (the id is in the hash), only while that server is uninitialized, is compared in constant time and rate limited per client address (F6, F14, `README.md:811` "A stolen or replayed setup token"). It lives in the volume of the pod until the server is clustered.

### 13.3 The accounts and who can read what

| Secret | Keys | Who can read it | Never |
|---|---|---|---|
| `N-admin-bootstrap` | `admin-username` (default `root_admin`; a name that starts with `kingres`, `pg_` or is `postgres` is refused, `init.go`), `admin-password` (12 to 1024 characters, F11) | **chart mode:** the formation Job's service account, which is a hook resource deleted with the Job. **Operator mode:** the operator, by name, during the formation (it makes the Secret with a random password when the user gave none, and deletes it when the formation is `Complete`) | mounted in a pod, passed in an environment variable, printed in a log, an event, a status or `NOTES.txt` |
| `N-operator` | `password` (32 random characters), `previous` during a rotation | the service accounts of the formation Job and of the operator, by name | the same |
| `N-formation` | `key` | the same service accounts, and the init containers by volume mount | the `kingresd` container |
| `N-metrics` | `token` | the pods (as `KINGRES_METRICS_TOKEN`), the Prometheus that scrapes | a token that can only read metrics; it is the one value that reaches a pod's environment |
| `N-rest-tls` | `tls.crt`, `tls.key` | the pods (mounted), the operator in CA mode (to renew) | |
| `N-ca` (a ConfigMap) | `ca.crt` | everyone in the namespace | |

- **One Secret per purpose** because RBAC reads a Secret whole: the human administrator's password must not be in the Secret the operator reads for its whole life. The **first administrator** is the person's account (`admin-username`, `admin-password`): the person signs in with it to the console. In chart mode nothing keeps the right to read it after the Job ends; in operator mode the operator reads it during the formation and removes a Secret it made itself at the end of it, and **for a Secret that the user made the operator keeps the right to `get` it by name until the user deletes it, which RBAC cannot limit in time** (Th17). The guide tells the person to change the password in the console and delete the Secret.
- The **operator's account** is a role of its own (`k8s_operator`, matching `^[a-z_][a-z0-9_]{0,62}$`, not reserved) with the cluster role `kingres_admin`, because adding a server needs it (`addServer` is `kingres_admin`, the other server operations `kingres_ops`, `openapi.yaml`). Its sessions are in memory, per server (F23), re-made on a 401, never logged. Every operation it makes is in the audit log of `kingresd` under that account, so a person reading the audit log can tell what the operator did (K14). Whether to hold `kingres_admin` at all is K-h.
- No Secret, key or token is ever written to the status, the events, the logs of the operator or of the Job, or the Helm notes. A test searches the logs and the events of a full scenario for the secret values (T19).

### 13.4 The formation record

The record answers "has this cluster been formed?" even when the resource or its status is lost, so that a lost status cannot lead to a second `initCluster` on a different pod (K5).

- It is a ConfigMap `N-formation-record` **without an owner reference**, so that deleting and recreating the `KingresCluster` or the Helm release does not lose it. Its data: `phase` (`Initiating`, `Initialised`, `Complete`), `initiator` (the server id), `clusterId` (once known), `startedAt`, `appliedInitial` (a list of the one-time settings that were applied).
- It is created with a create that fails if it exists, before the first call of `initCluster`: two controllers (two replicas, a Job and an operator) cannot both pass this point. The operator additionally holds a leader-election lease (section 16.3).
- Its deletion is the way a person says "I really want a new cluster in these pods" (the volumes were wiped on purpose); the guide documents it. Deleting it does not touch any pod or volume.
- In adoption (13.1 step 2) the record is rebuilt from the pods' `clusterId` when it is missing and the pods are clustered.

### 13.5 The formation Job of the chart

The chart's formation Job is a Helm hook (`post-install`, `post-upgrade`; delete policy `before-hook-creation,hook-succeeded`; `backoffLimit: 3`; `activeDeadlineSeconds: 3600`) that runs `kingres-operator form` from the **operator image** (`kingres/operator:<version>`): the same `formation` package, one shot, with no controller. So a cluster installed by the chart alone depends on the operator **image** at install time and on no running operator, ever. A scale-up by `helm upgrade --set servers=5` creates the pods (Parallel) and the `post-upgrade` Job adds them (steps 5 and 6). The Job runs as uid 10001-like non-root with a read-only root file system and no capabilities; its service account, role and binding are **hook resources deleted with the Job** (so no standing access remains, Th17), and the `Role` is namespaced and allowing `get` and `list` on pods, `get` on the StatefulSet (the owner check of 13.1 step 1), `get` on `pods/log`, `get` on the Secrets of 13.3 by name, and `create`, `get` and `update` on ConfigMaps (the record). Its network access is allowed by the cluster's NetworkPolicy (section 10).

### 13.6 Threat list

The assets: the setup tokens, the administrator's and the operator's passwords, the formation key, the cluster's CA key (which never leaves the first server, `README.md:747` "Certificates"), the REST certificate's key, the pin's integrity, the cluster's membership. The attackers: **N**, a workload in another namespace; **S**, a workload in the same namespace without special rights; **P**, a compromised pod of the cluster; **O**, a compromised operator; **A**, an attacker on the network between pods; **R**, a person with `get secrets` in the namespace; **U**, a person who may create `KingresCluster` resources.

| Id | Threat | Mitigation | Residual, stated | Test |
|---|---|---|---|---|
| Th1 | A sniffs or alters the REST calls of the formation (the administrator's password, the operator's token) | TLS on the REST port from the first start; the caller verifies the chain and the name; no plain HTTP anywhere (K6) | the shared REST key (Th6) | T16 |
| Th2 | N or S reaches 8091 of an uninitialized pod and calls `initCluster` or `addServer` with a guessed token | NetworkPolicy admits 8091 only from the selectors (default: the operator, the Job, the cluster's pods); the token is 256 bits and rate limited per address (F14) | a cluster whose CNI does not enforce NetworkPolicy relies on the token alone, which is strong; the notes say so | T17 |
| Th3 | R reads `N-operator`, `N-formation` or `N-admin-bootstrap` | the chart's own RBAC grants nobody else; the guide says the namespace is the trust boundary and the cluster should have its own namespace, with Pod Security "restricted" and encryption of Secrets at rest | a person with `get secrets` in the namespace has the operator's account and the formation key. **This is the same trust level as the product's design D3** (every server is fully trusted by every other); it is not hidden | T18 |
| Th4 | S creates a pod with the cluster's labels to pass the NetworkPolicy and reaches 8092, 5432 and the standby ports | the instances accept a peer only with a certificate signed by the cluster's CA (`hostssl ... cert`, F16), so an address is only a filter; 8092 needs the same certificate | creating pods in the namespace is a right that includes mounting the Secrets (Th3) | T17 |
| Th5 | A is between the leader and a new pod at the first contact (the bootstrap certificate has no common root) | the pin, read through **two independent channels** that must agree: the log of the pod through the API server (A), and the REST state over TLS with the token (B); `addServer` is refused before the token is sent when the certificate differs (F12, `test-compose.sh:272-284`); there is no `allowUnpinned` | an attacker who controls both the API server and the REST key | T19a |
| Th6 | P presents the REST identity of another pod (the key is shared) | accepted and written (section 8.3): a compromised server can already act as any role on all servers (F15); per-pod certificates by a CSI driver are a later increment | | |
| Th7 | The formation key or one token leaks | tokens work only on an uninitialized server and only until it is clustered (F6, F14); the key allows deriving tokens of future servers: it can be replaced by editing the Secret (an uninitialized pod is restarted to re-seed, 13.1) | until a pod that is joining is clustered, a leaked token can add it to the leaker's cluster (the README statement, `:811`): keep the internal port closed to untrusted networks, which the NetworkPolicy does | T18 |
| Th8 | A server that left the cluster is added again with an old token | it reset itself and has a new random token that nobody knows (F18); the old derived token no longer matches until a restart re-seeds it, which only the operator does | | T6 |
| Th9 | The operator's password is stolen from the Secret or from memory | the Secret is readable by the operator's service account only (RBAC with `resourceNames`); never in a pod, an environment variable or a log; the operator can rotate it by `updateRole` of its own account (section 16.5) | an attacker with the password is `kingres_admin` of the cluster until it is rotated | T19 |
| Th10 | O (the operator image or process is compromised, or buggy) | namespaced RBAC by default; Secrets by name only (`get`, `update`, `delete` with `resourceNames`; `create` cannot be limited) and **no `list` or `watch` on Secrets**: the operator reads its Secrets uncached and the controller library's cache is limited to objects the operator labels; no `pods/exec`; no verb on volume claims; no `pods/create` by default (the image pre-check is a documented manual step, 15.2); read-only root file system, no capabilities; the image is in the signed sums; the dependencies of its module are recorded and isolated (F28); it is not on any path of the data (K7) | **An operator that may write StatefulSets, delete pods and read `pods/log` can run any pod in its namespace, mount any Secret of the namespace and read it back from the log. No RBAC rule narrows this (`resourceNames` does not restrict `create`, a pod template is free, and `pods/log` is for every pod of the namespace).** So the namespace is the operator's trust boundary: it can read every Secret of its namespace and the logs of every workload there, delete the cluster's pods, and act as `kingres_admin` of the clusters it manages; it cannot delete a volume claim (K4). An optional `ValidatingAdmissionPolicy` (CEL, no webhook, P8) shipped by the operator chart (`admissionPolicy.enabled`) refuses a StatefulSet written by the operator's service account that mounts a Secret other than the cluster's named ones; it narrows a bug and a stolen token used directly against the API, and it is not a defence against code that is the operator | T18 |
| Th11 | U creates a `KingresCluster` so that the operator talks to an arbitrary address or reads an arbitrary Secret | the resource has no address field: the operator talks only to the pods whose names it derives and whose owner it checks; a Secret is referenced by name in the same namespace, and only the keys the schema defines are read; the `image` field runs an image in a pod that has no service account token and no access to the operator | a person who may create the resource in a namespace may create pods in it (the image field); the CRD's RBAC is the namespace's | T20 |
| Th12 | A second formation after the status was deleted (K5) | the record without an owner reference; adoption by `clusterId`; the stop on `FormationRecordedButPodsEmpty` | | T5 |
| Th13 | A pod named like an expected pod (`N-3`) is created by an attacker before the StatefulSet scales, to receive a token or to feed a pin | the procedure checks the pod's `ownerReferences` against the StatefulSet's uid; the pin (A) is read from that pod object's log | | T19a |
| Th14 | The name resolves to another address (a poisoned cluster DNS) | the first contact is pinned (Th5); later contacts verify the cluster CA and the server's name (F15) | | |
| Th15 | A pod IP is reused by another pod after its owner died | the instance's rule is `cert`: an address is only a filter, a certificate is required (F16) | | T17 |
| Th16 | A secret value reaches the logs, events, status or the Helm release | the operator and the Job log by a closed set of fields; the status holds ids, versions and conditions only; Helm's release Secret holds generated values only with `auth.generate` (documented: use `auth.existingSecret`, which Helm never sees, for anything but a trial) | | T19 |
| Th17 | The first administrator's password lingers in `N-admin-bootstrap` | chart mode: the Job's service account, role and binding are hook resources deleted with the Job; operator mode: the operator removes a Secret it made at the end of the formation | a Secret the user made stays readable by the operator by name until the user deletes it (13.3); the guide says to delete it | |
| Th18 | The Kubernetes API's storage is not encrypted | out of scope of the product; the install guide requires encryption of Secrets at rest for production | | |
| Th19 | The setup token file stays in the volume after a join that failed | a failed join leaves the node uninitialized with the token valid (F11); the token is the derived one and is useless to a stranger who cannot reach the port (Th2) | | |
| Th20 | The REST port of a server is reached from outside the cluster with a LoadBalancer | the Service is `ClusterIP` by default; a `LoadBalancer` is the person's choice and `loadBalancerSourceRanges` is offered; setup is no longer possible after the formation (F14: 422 `node_state_invalid`) | the REST login of a cluster that is published is exposed to password guessing as any login (the existing rate limit applies, F14) | |
| Th21 | The data volume of a server (its TLS key, the service credentials, the ledger keys and, on the server that created the cluster, the CA key) is mounted by a pod that someone in the namespace creates, or copied by a CSI snapshot | the namespace is the trust boundary (Th3); claims are never created or deleted by the operator; Pod Security and RBAC of the namespace; the CA key escrow (K-n) so that the cluster survives the loss of that volume, and the guide's instruction to copy `pki/ca.key` and `pki/revoked.json` off the cluster when the escrow is off | whoever reads a data volume has that server's keys and, on one server, the CA key (F33): a cluster's CA key is as exposed as its volumes. An escrow that is on puts a sealed copy on every recipient's volume (`README.md:3202`) | T18 |

## 14. The collisions with the StatefulSet

A StatefulSet has behaviour of its own. Each row is a place where it collides with `kingresd` being the authority (F19), and how the design avoids the collision. R1 to R3 are fixed at creation (`podManagementPolicy`, `serviceName` and the claim templates are immutable in Kubernetes): the chart's template check refuses to change them on `helm upgrade`.

| # | Behaviour of the StatefulSet | Collision | How it is avoided |
|---|---|---|---|
| R1 | `OrderedReady` creates pod N only when N-1 is Ready, and deletes in reverse | After a stop of every pod, a server may not become ready until a majority of the cluster is up (a primary that fenced itself waits for its lease, F22), so pod 0 never becomes ready and pod 1 is never created: a deadlock on a cold start **[Needs verification, T8: whether a clean stop leaves a primary that starts without a majority]** | `podManagementPolicy: Parallel`: every pod is created and deleted at once; the order of joins is the formation's (13.1), the order of restarts is the upgrade run's. Parallel does not weaken any rule: nothing in KingresDB depends on the pods' start order |
| R2 | A change of the pod template makes the controller replace the pods itself, from the highest ordinal down, with an optional `partition` | The order is wrong for KingresDB: the manager leader's server last and the others in the order of the upgrade run (F27, P19D section 9; the older recommendation of "standby-only servers first" selects nothing in the chained placement); a replacement restarts a primary with a write pause and during mixed versions no switchover may run | `updateStrategy: OnDelete`: the controller never replaces a pod because the template changed. The chart (alone) leaves the person to delete the pods in the order the guide or phase 19's run names. The operator deletes them in that order (section 15). A pod that is recreated for another reason (a node loss) while the template is new starts with the new image: that is a restart of one server in an unplanned order, which the mixed-version rules allow and the run tolerates (it pauses and says so) |
| R3 | Volume claims: created per pod, kept when a pod is deleted, optionally deleted on scale-down | Deleting a claim deletes a server's data, including the only copy of a standby's or primary's recent data | `persistentVolumeClaimRetentionPolicy` is `Retain` for both events (K4). Nothing deletes a claim; the operator lists the claims of removed servers and a person deletes them |
| R4 | Scale-down removes the highest ordinal pod, whatever it holds | Removing a server that owns buckets, standbys of other groups or the map group without a drain loses redundancy or data placement, and the server stays in the catalog as a dead one | **Chart alone:** the notes and the guide say: `kingres-cli server drain <id> --remove-when-done`, wait for the task, then `helm upgrade --set servers=N-1`. **`Parallel` removes every excess pod at the same time** (P4), so a drop of two or more servers in one step would remove several servers without a drain and, at three servers, the majority: the chart's template refuses a decrease of `servers` by more than one against the live StatefulSet (`lookup`; under a dry run it warns), and the CRD's CEL rule refuses it too; the operator goes one at a time. A `kubectl scale` that skips the drain is **recoverable for the data** (the claim is kept and the identity is stable, so scaling back up returns the same server with its data) **but not for availability** while it lasts: the cluster treated the servers as lost. **Operator:** it asks `drainServer` with `removeWhenDone` for the server of the highest ordinal (and `previewServerDrain` first, to show what stands in the way), waits until the server is out of the catalog, and only then lowers `replicas`; it raises `replicas` again if someone lowered them by hand (section 16.4) |
| R5 | A pod on an unreachable node stays `Terminating` or `Unknown`; the controller does not replace a pod until it is force-deleted, and the node controller evicts it after about 5 minutes | A force-deletion of the pod while the node is merely partitioned could start a second `kingresd` with the same identity on the same volume (with network storage, if the old node still holds it) | The operator **never force-deletes a pod** and never deletes a node. Failover is `kingresd`'s: after the failure timeout the leader sees the server `dead`, and if automatic failover is on, promotes (F19, leases and the watchdog stop a primary that cannot renew). After a person confirms the node is gone, the guide's procedure is to taint the node `node.kubernetes.io/out-of-service` (GA in 1.28; Kubernetes then deletes the pods and detaches the volumes in the right order, **[Needs verification, T32]**), or to delete the node object; a bare `kubectl delete pod --force` leaves the volume attached to the lost node (Multi-Attach) until the attach/detach controller force-detaches it. The guide gives the commands and the check to make first |
| R6 | A voluntary eviction (a node drain, the autoscaler) deletes a pod | An eviction of the pod that holds a primary restarts it with a write pause of the group (no planned switchover is done, and none may be done during mixed versions, F26) | A PodDisruptionBudget with `maxUnavailable: 1`; **the operator sets it to 0 while the cluster is not healthy** (a server not live, a group without its full standbys, `versionMismatch`, a rebalance, a failover or an upgrade running, an unresolved alert of severity critical), so an eviction waits, and to 1 when the cluster is healthy again. The pods carry `cluster-autoscaler.kubernetes.io/safe-to-evict: "false"` by default. The operator does not hold the budget at 0 for a state that only a person can resolve (for example a node loss with automatic failover off, K-i: it holds 0 for a bounded time, then reports `PdbOverrideNeeded` and sets 1, because a PDB at 0 also blocks the node drains of a managed Kubernetes upgrade and the autoscaler); the guide gives the override (delete the budget). The guide: drain one node at a time and wait for the cluster to be healthy in between; the write pause of a primary's restart is the one of phase 19 (measured there, decision U3). A pod's `preStop` hook makes no call to REST (no credentials in pods, K7) |
| R7 | `terminationGracePeriodSeconds` | A short value turns every stop into a crash (F1) | K9: 180 s |
| R8 | Container restarts by the liveness probe | A restart of the container is a hard stop of the instances | `/healthz` only (K9) |
| R9 | Pod IP changes at every recreate | The other servers' `pg_hba.conf` lists IPs (F16) | C3 (K3) |
| R10 | `kubectl rollout restart statefulset` | With `OnDelete` it does nothing; a person who expects a restart is told by the notes | |
| R11 | Autoscalers (HPA, VPA, in-place resize of a running pod's resources) | A memory limit changed under a running server does not change the quota, and the PostgreSQL settings do not follow (section 12) | The guide: no autoscaler on this StatefulSet; a change of resources is a staged change of the resource (K8) |
| R12 | Service mesh sidecars | A proxy in front of the PostgreSQL protocol, the internal mTLS and the REST TLS breaks the pin and the certificate rules | Not supported; the chart sets the common annotation that disables injection and says so |

## 15. Upgrades

**What an upgrade is on Kubernetes.** The pod's image changes from `kingres:<old>-pg<major>` to `kingres:<new>-pg<major>`, same major (K10, F26). The bundled extensions are in the image (F7), so the libraries change with the pod; the SQL objects of each database are still updated by `ALTER EXTENSION ... UPDATE` after every server runs the new libraries (F26). There is no package, no helper, no GitHub fetch and no root. **Phase 19's design does not cover this today** (it refuses a cluster with a container server, F27): section 15.1 says what has to change in it, and until the owner decides that, the operator does not carry out upgrades (15.3).

**The mixed-version rules** ([guide/upgrade.md](../guide/upgrade.md) lines 21 and 43-49, and P19D section 9) hold unchanged: from the first restart with the new library until every server has run the update, distributed scans and fan-out writes fail while single-key reads and writes keep working; the cluster state `mixed` blocks `server.add`, `server.remove`, rebalance, table operations and a planned switchover until the final check; the routing settings are off in the window. These are `kingresd`'s to switch and to refuse, not the operator's (K1); the operator's part is to hold every action of its own while the state stands (scale, re-adding a lost pod, restarts, certificate rotation), because `server.add` is refused during the window.

### 15.1 What phase 21 asks phase 19 to change (an open point, not an assumption)

The sources are the phase 19 design (P19D, branch `p19-upgrade`, `kingres/docs/design/cluster-upgrade-phase19.md`: sections 4, 9, 12, 16) and the roadmap text. **The phase 19 owner has to agree to each of these before phase 21's update can be built** (section 24, K-q); none is decided by this document.

- **A1. Reverse Q5 and preflight P3 for a cluster whose servers all run from the image.** P19D refuses such a cluster ("no server runs from the container image", Q5 recommends refusing the whole run). The change: a cluster in which **every** server reports `packaging: image` is upgraded by an image variant of the run; a cluster with a mix of images and packages stays refused, with the server named.
- **A2. One field for one fact.** P19D already recommends that the helper's `status` report `packaging` (`image`, `deb`, `rpm`). A container has no helper, so `kingresd` reports `image` itself, from an environment variable of the image (`KINGRES_PACKAGING=image`), in the same REST field that P19D adds for the other two. This phase adds **no second field** for that fact. It adds one for another fact, who restarts the pod: `orchestrator` (`none` or `kubernetes`, from the setting of the same name, section 17), which only the peer refresh (C3) and the console's notice use.
- **A3. An image variant of the run's per-server steps, with the same conditions.** `Receive and verify on <server>` and the fetch do not exist for an image (no files, no helper, no sums: the image is chosen by the digest of the registry, not by the signed sums; the signed sums still list the image archive, section 18). `Install on <server>` becomes `Await image on <server>`: the run **publishes which server it waits for** (an additive field of the run's status, `awaitingServer`, and the step's detail) and waits for that server's own `kingresd` to report the target version. `Wait for <server>` is **unchanged** (every instance running, every standby in sync and back in `synchronous_standby_names`, the standby of this server's own group streaming and in sync, the server's own version) because it is what protects the next restart. The list of steps of the variant is frozen like the other (P19D section 12). The order is P19D's (the manager leader's server last, the others by id, recomputed from the topology before each); **this document no longer uses the "standbys first" order**.
- **A4. The confirmations of the start request are the person's and are passed through** (P19D P9, P11, P13: the backup exists and is restorable, the outage accepted per group, the typed target version, a visibility gap). The operator carries them from the resource unchanged and never supplies one (K8).

**What the operator does in a run** (15.2) is only: delete the pod that `awaitingServer` names and wait for it to be Ready. It does not choose the order, does not decide `Wait`, does not pause or cancel the run.

### 15.2 The operator's part (once A1 to A4 exist)

1. **Stage.** A change of `spec.version` is recorded in the status (`UpdatePending`, with the target and a revision number). Nothing restarts (K8).
2. **Check the image on the nodes.** The failure to avoid is an `ImagePullBackOff` after the first server was restarted. **Default (`update.imageCheck: Manual`):** the guide gives a `kubectl run` command that pulls the image on the nodes that host servers and prints `kingresd -version` (`main.go:87`); the operator cannot verify that it was done, and the stage `Await image` pauses the run if a pod does not start (the run's own rule, P19D section 12). **Opt-in (`update.imageCheck: Pod`):** the operator runs a short-lived pod per node itself, which needs the verb `pods/create` and therefore widens the operator's reach to "can run any pod in its namespace" (Th10); the operator chart then ships the `ValidatingAdmissionPolicy` that lets the operator's service account create only a pod with one container of the target image, no volumes and no service account token (CEL, no webhook, P8, **[Needs verification, T7]**). The first release offers `Manual` and `Pod` and defaults to `Manual`, because the default must not widen what the threat list can claim.
3. **Approve.** The operator waits until `spec.update.approve` names this revision **and carries the confirmations of A4**; with any missing it does not start (K8, T35).
4. **Preflight.** It reads the preflight of phase 19 (the same list, now for the image variant) and the Kubernetes side (all pods ready, the budget at 0 for the duration), and stops with the reasons if either fails.
5. **Start the run** as the operator's account with the confirmations passed through, and **patch the StatefulSet's template** to the new image at that moment (not before: a pod recreated by an accident earlier would start the new image out of order; a pod recreated by Kubernetes for another reason during the window starts on the new image anyway, and the run's `Wait` and its order recomputation from the topology handle it, P19D section 9). The operator's work is then a loop: read `awaitingServer`; delete that pod (never force); wait until it is Running with the new image and Ready; the run goes on by itself.
6. **After the run:** the run did the extension updates and cleared the state `mixed` in its final check. The operator restores the PodDisruptionBudget, clears `UpdatePending`, records the new version, and only then resumes its held scale-up or re-add.

While the run is on, the operator refuses (and records as pending) any other change that would touch pods: a scale, a memory change, a certificate rotation.

### 15.3 When phase 19's image variant is not there, or the operator is not

- **Chart alone, and the operator before A1 to A4 are accepted.** `helm upgrade` with a new `appVersion` changes the template and restarts nothing (R2). The guide gives the **manual procedure** of [guide/upgrade.md](../guide/upgrade.md) as the only one: delete the pods one at a time, the manager leader's server last, wait for each server to be healthy, its standbys to stream and be in sync, then update the extensions in every database on every server with the routing settings off in the window (a recommendation and not a tested procedure, F26). The guide also gives the manual image check of 15.2.
- **No operator-driven update before A1 to A4.** The first release of the operator carries out formation, scale and the staged changes that need no run (a memory limit change is a restart of one server at a time by the same manual rule), and **says plainly that it does not upgrade a cluster** until phase 19's image variant exists. This is why K-b makes the operator's update (build-order step 13) wait for the owner's answer to K-q.
- **No downgrade.** A target version lower than the version of any server is refused (K10, F26); the operator never changes an image back, and an image that does not start is repaired by a person (the stop state of P19D section 12).

### 15.4 Upgrading the chart and the operator themselves

The cluster chart and the operator chart are versioned with KingresDB (section 18). `helm upgrade` of the operator replaces its Deployment only; the pods of the clusters are untouched (K7, K8), and the new operator reads the state of every cluster (status, record, the run's status) and continues what the old one was doing. The CRD is installed from the chart's `crds/` directory, which Helm does not upgrade; the operator chart therefore ships the CRD as a template guarded by `crds.install` and the guide gives `kubectl apply --server-side` for the manual way. The version of a resource is `v1alpha1` in the first release; a change that is not additive gets a new version with a conversion before it is made. **Skew rule [Recommendation]:** an operator manages clusters of its own KingresDB version and of the previous release, and says `UnsupportedVersion` for a newer one (it reads the version of a server from `getThisServer`).

## 16. The operator

### 16.1 Shape

A Go module of its own, `kingres/operator` (`github.com/KingresDB/Kingres/kingres/operator`), so that the Kubernetes libraries are not dependencies of `kingresd` (F28; section 18). One binary, `kingres-operator`, with two modes: `manager` (the controller, a Deployment) and `form` (the one shot of the chart's Job, section 13.5). Packages:

| Package | Role |
|---|---|
| `api/v1alpha1` | the types of the custom resource and its CRD schema with CEL rules |
| `internal/formation` | the formation procedure of section 13 (standard library only: its Kubernetes calls are a small hand-written client of the in-cluster API; its REST calls are the client below). Used by both modes |
| `internal/kingres` | the REST client of `kingresd`: a **closed table** of the operations it may call (16.6), one session per server, TLS with the CA of `N-ca`, no redirect following, timeouts, and a response size limit. The request and response types are the operator's own narrow structs, and a test compares the table and the fields with `kingres/api/openapi.yaml` (K1) |
| `internal/builder` | the objects of section 7 built from a resource: the same pod template as the chart (K12) |
| `internal/controller` | the reconcile loop (16.3) |
| `internal/status` | the computation of conditions and the summary from REST reads |
| `internal/tlsca` | the operator's own CA mode of section 8.3 |

### 16.2 The custom resource

Group and name: `KingresCluster`, version `v1alpha1`, namespaced, short name `kdb`. The **API group** is K-j (it must be a name the project controls and it cannot be changed without a migration); this document writes `<group>`.

```yaml
apiVersion: <group>/v1alpha1
kind: KingresCluster
metadata: { name: prod, namespace: db }
spec:
  servers: 3                       # pods; 1 trial, 2 only with acceptTwoServers
  postgresMajor: 18                # immutable
  version: "0.4.0"                 # KingresDB version; image kingres/kingres:<version>-pg<major>
  image: { repository: kingres/kingres, digest: "", pullPolicy: IfNotPresent, pullSecrets: [] }
  resources: { memory: 8Gi, cpu: "1" }
  storage: { size: 200Gi, className: "", accessModes: [ReadWriteOnce] }
  replication: { standbysPerGroup: 1 }       # initial, applied once
  initial:                                   # applied once at the formation; never reapplied
    clusterName: prod
    durability: sync
    sharding: true
    ledger: true
    autoFailover: false
    networkRules: []
    caKeyEscrow: true                        # K-n: switch the CA key escrow on at the formation
  auth: { secretPrefix: prod, rotateOperatorPassword: 0 }   # the Secrets of section 13.3 (prod-admin-bootstrap, prod-operator, prod-formation, prod-metrics); made by the operator when absent
  tls: { mode: operator }                    # operator | certManager | secret
  scheduling: { antiAffinity: preferred, topologySpread: true, nodeSelector: {}, tolerations: [], priorityClassName: "" }
  services: { client: { type: ClusterIP }, console: { type: ClusterIP } }
  networkPolicy: { enabled: true, clientSelectors: [], consoleSelectors: [] }
  update:                                    # K-m, K8: no automatic mode in the first release
    imageCheck: Manual                       # Manual | Pod (15.2)
    approve: { revision: 0, backupConfirmed: false, acceptedOutages: [], acceptVisibilityGap: false, typedVersion: "" }
status:
  observedGeneration: 4
  phase: Ready                      # Forming | Ready | Degraded | Updating | Scaling | Blocked
  clusterId: 7d1f2c0e-...
  version: "0.4.0"
  formation: { phase: Complete }
  servers:
    - { name: prod-0, serverId: prod-0.prod-hl.db.svc, pod: Ready, state: live, version: "0.4.0", managerLeader: true }
  scale: { phase: "", server: "", taskId: 0 }           # a scale-down in progress
  update: { target: "", revision: 0, phase: "", awaitingServer: "" }
  orphanedVolumes: []
  certificateExpiresAt: "2028-11-29T00:00:00Z"   # the REST certificate (failure 18)
  autoFailover: { enabled: false }
  alerts: { critical: 0, warning: 0 }
  conditions: [ ... ]
```

The status holds ids, versions, counts and conditions, **never a secret and never an address that could be used as a destination by someone else** (Th11, Th16). The **conditions** (type, status, reason, message, observed generation), all following the Kubernetes convention: `Available` (a majority of servers live), `Formed`, `Healthy` (no critical alert, every group has its full standbys, no `versionMismatch`), `Progressing` (a scale or an update), `RestartRequired` (a staged change), `UpdatePending`, `Blocked` (a reason a person must resolve: `FormationRecordedButPodsEmpty`, `ClusterIdentityConflict`, `PinMismatch`, `ServerLost`, `UnsupportedVersion`, `ImageCheckFailed`, `NameTooLong`, `FormationFailed`), `CaKeyNotEscrowed` (a warning while the escrow is off, K-n, F33), `PdbOverrideNeeded` (R6), `CertificateExpiring` (30 days before, failure 18), `AutoFailoverOff` (informational, K-i). The printer columns of `kubectl get kdb` are servers, ready, version, phase and age.

**Validation without a webhook (K-d, rule of section 2).** The CRD's OpenAPI schema and CEL rules (`x-kubernetes-validations`, P8) make `postgresMajor` immutable, make `initial` and `replication` immutable after the formation, forbid `servers` of 2 without `acceptTwoServers`, refuse a name whose longest server id would exceed 63 characters (K2), refuse a lower `storage.size`, and require `resources.memory` at or above the minimum of section 12. The operator checks the same rules again (the CRD can be older than the operator) and reports `Blocked` instead of acting.

### 16.3 The reconcile loop

Level-based: each pass reads the world and makes it equal to the resource, one small step at a time; **no state is kept in memory that is not also in a Kubernetes object** (K7, K5), so a killed operator loses nothing. One pass per resource at a time. Events: a change of the owned StatefulSet, Pods, PVCs, Services, the ConfigMaps by name (the Secrets are read by name at each pass, uncached, because the operator has no `list` or `watch` on them, 16.7), and a requeue every 30 s to poll REST (the cluster's own state changes without Kubernetes noticing). Leader election by a `Lease` so that two replicas of the operator never work at once (the formation record, Th12 of 13.6, is the second guard).

The order inside a pass:

1. **Validate** the resource (16.2); stop with `Blocked` on a failure.
2. **Own the objects** of section 7 (`managedBy: operator`): create the missing ones, repair drift (labels, the StatefulSet's `replicas` and template when no update is running, the Services, the PodDisruptionBudget, the NetworkPolicy, the Secrets that are its own), never touch the claims (K4). The StatefulSet is created with `OnDelete`, `Parallel` and `Retain` (R1 to R3).
3. **TLS** (8.3): make or renew the CA and the leaf in CA mode; for the other modes check that the Secret exists.
4. **Form or adopt** (13.1), when the cluster has no `Complete` record, or when a pod is uninitialized.
5. **Observe**: sign in on one ready server, read `listServers`, `getReplicationTopology`, `getFailoverStatus`, `getRebalanceStatus`, `listAlerts` and the cluster settings; compute the conditions; write the status. A server that does not answer is reported, not acted upon.
6. **Scale** (16.4) if `spec.servers` differs from the servers in the cluster and nothing else is in progress.
7. **Update** (section 15) if a staged change is approved or `spec.version` changed and is approved.
8. **PodDisruptionBudget**: `maxUnavailable` 0 while `Healthy` is false or a scale or update runs, 1 otherwise (R6).

**The operator's steps and what a crash leaves.** Every step is a call that can be repeated; the table is the crash test (T25).

| Step | Persistent mark | After a kill in the middle |
|---|---|---|
| Create an object | the object itself | the next pass sees it or creates it (create-or-update by name) |
| Make the formation record | the ConfigMap (create-only) | the next pass sees the record and goes on from its phase |
| `initCluster` | the record `Initiating`, then the node's own state and `setupTask` | the next pass reads the node's state: running (wait), done (go on), failed (repeat the call) |
| Make the operator's account | the node's role | the next pass signs in with it; if the role exists with another password, the human administrator's session resets it (the call is idempotent) |
| `addServer` of a pod | the `server.add` task in `kingresd`, its id in `status.scale` | the next pass finds the task or the server in `listServers` and does not post it a second time (`addServer` of an existing id is refused with 409, F9) |
| Drain and remove | the `rebalance` task id in `status.scale.taskId`, the server's state | the next pass reads the task; the removal is `kingresd`'s task that survives the restart of the operator (F21) |
| Lower `replicas` | the StatefulSet's field | taken only when the server is out of the catalog; if the server is still in it, the pass does nothing |
| Delete a pod for an update | the run's `awaitingServer` and the pod's own state | a pod that is already being deleted is not deleted again; a new pod with the new image is waited for |
| Patch the template for an update | the template's image | idempotent |

### 16.4 Scale, rejoin, status

- **Scale up.** `replicas` is raised; the new pods start uninitialized; step 4 adds them one at a time (13.1 step 5). A new server is `pendingRebalance` until a rebalance moves buckets to it: **the operator holds a scale-up while the cluster state is `mixed`** (`server.add` is refused then, P19D section 9) and resumes it after the final check; the operator does **not** start a rebalance (K1); the status says `pendingRebalance` and the guide says to start one in the console when the person wants data on the new server (the Rebalance page, `startRebalance`; databases created afterwards spread over all servers at once, `README.md` "Joining").
- **Scale down.** For the highest ordinal: `previewServerDrain`; if it lists blockers (F21: the last server, a map group that cannot be handed over, a degraded group, ordinary tables that leave with the server and need `acknowledgeLocalData`, a ledger schema) the operator stops with `Blocked` and the blockers in the message and changes nothing; a blocker that needs a person's acknowledgement is never acknowledged by the operator. Otherwise `drainServer` with `removeWhenDone: true`; follow the task in `status.scale`; when the server is out of the catalog, lower `replicas`; the claim stays (K4) and is listed in `status.orphanedVolumes`. A drain that fails leaves the server `draining` (F21): the operator reports it and does not retry by itself more than a set number of times; the person decides (`PATCH /servers/{id}` back, or cancel).
- **A server removed by a person in the console** (or a pod that left the cluster by `leaveCluster`) is uninitialized and not in the catalog while its ordinal is below `spec.servers`. The operator **adds it again** (the resource says the cluster has that many servers) and records an event that says why; to shrink the cluster the person lowers `spec.servers`. The guide says this in the same place it describes the console's remove action.
- **Replicas changed by hand.** If someone sets the StatefulSet's `replicas` below the resource's count, the operator sets it back (R4: the pod returns as the same server, with its data); if above, it also sets it back and adds nothing.
- **Status.** Written from REST reads and the pods' conditions; never from a guess. A server's `state` is `kingresd`'s (`live`, `pendingRebalance`, `suspect`, `dead`, `draining`, `decommissioning`, F17); the pod's own condition is separate (`pod: Ready|NotReady|Missing`), because a `NotReady` pod is not a `dead` server (8.2).

### 16.5 Credentials, rotation, the operator's own safety

- The operator signs in with `k8s_operator` on the server it talks to and keeps the bearer token in memory only (F23); on 401 it signs in again; the login's rate limit is per client address and name (F14), so the operator signs in once per server and reuses the token, and backs off on 429.
- **Rotation of its password** (`spec.auth.rotateOperatorPassword`, a counter): the operator makes a new random password, calls `updateRole` on its own account, then updates the Secret; the order is the one that cannot lock it out: it writes the new value to a second key of the Secret first, calls `updateRole` with its current session, then makes the second key the current one; a crash between the steps is resolved by trying both keys at the next sign-in. **[Needs verification]** whether `updateRole` of one's own password is permitted for a `kingres_admin` session (T19).
- The operator never prints, logs, events or stores a secret (13.3); its Deployment runs non-root, with a read-only root file system, no capabilities, no host namespaces, a `seccompProfile`, and its own service account with the `Role` of 16.7.
- **Not on the path of the data** (K7): the pods have no credentials for the Kubernetes API, no probe depends on the operator, `kingresd` never calls it, and every action is a call the operator makes. When the operator is down the cluster serves, fails over (if enabled, `kingresd`'s) and restarts a crashed container by the kubelet; what it loses is the reconciliation: no scale, no update, no repair of a deleted Service, no PDB toggling (the PDB stays at its last value).

### 16.6 The REST operations the operator may call

A closed list, compiled in (K1). Everything else is refused by the client before a request is made.

| Operation id | Used for | Role | Once or continuous |
|---|---|---|---|
| `getHealth`, `getReadiness`, `getNodeState` | the pods' state before sign-in, the pin (B) | none | continuous |
| `initCluster` | formation | setup token | once |
| `login`, `getSession` | its own sessions | | continuous |
| `createRole`, `setRoleClusterRoles`, `updateRole` | its account | `kingres_admin` | once, rotation |
| `getThisServer`, `listServers`, `getServer`, `getCluster`, `getClusterSummary`, `getReplicationTopology`, `getFailoverStatus`, `getRebalanceStatus`, `listAlerts`, `getClusterSettings`, `getTask`, `listTasks` | observation | `kingres_readonly` and `kingres_stats` | continuous |
| `addServer` | formation, scale up, re-adding a server | `kingres_admin` | on demand |
| `previewServerDrain`, `drainServer`, `removeServer` | scale down | `kingres_ops` | on demand |
| `replaceNetworkAccess`, `updateClusterSettings` | the `initial` values | `kingres_admin` | once |
| `getCaEscrow`, `setCaEscrow` | switch the CA key escrow on at the formation and read its state, if the owner decides so (K-n); never `rotateCaEscrow` | `kingres_admin` | once, read continuous |
| `getThisServerSettings`, `updateThisServerSettings` | the memory quota derived from the container limit: read it after a scale-up and set it when it differs (section 12); **nothing else is ever sent in this body, which the client checks** | `kingres_readonly`, `kingres_admin` | on demand |
| the preflight, start and status of the upgrade run (phase 19, 15.1 A1 to A4) | updates, once phase 19 has an image variant | `kingres_admin` | on demand |

**Not on the list, so refused:** `failoverServer`, `restorePreferredPrimaries`, `abandonMapGroupBootstrap`, `resetAutoFailoverCounter`, `restartThisServerInstance`, `startThisServerInstance`, `stopThisServerInstance`, `restartPendingInstances`, `startRebalance`, `stopRebalance`, `applyConfigChange`, `revertConfigChange`, `updateServer`, `leaveCluster`, `renewServerCertificates`, `revokeServerCertificates`, `rotateCaEscrow`, every database, table, role (other than its own), grant and ledger operation, and every data transfer.

### 16.7 What the operator needs from Kubernetes (the `Role`), and what that really allows

A namespaced `Role` and a `RoleBinding` in each namespace the operator watches (the default: its own namespace; `watchNamespaces` or `watchAll` is an install value, and `watchAll` needs a `ClusterRole` that the notes explain). **This table is what the operator is given; Th10 says what it really allows, and the two must be read together.**

| Resource | Verbs | Limit |
|---|---|---|
| `kingresclusters` and `/status`, `/finalizers` | get, list, watch, update, patch | |
| `statefulsets` | get, list, watch, create, update, patch | no delete; the finalizer of the resource leaves pods and claims in place (K4, K13). **A StatefulSet's pod template is free, so this verb lets the operator run any pod in the namespace (Th10)** |
| `pods` | get, list, watch, delete | the delete verb only for the K4 and 13.1 reasons; no `pods/exec`; **no `pods/create`** unless `update.imageCheck: Pod` is chosen (15.2) |
| `pods/log` | get | needed for the pin (13.1); **it is for every pod of the namespace, not only the cluster's** |
| `persistentvolumeclaims` | get, list, watch | **no delete, no create, no patch** (K4; volume expansion is a later increment and will add `patch` with its own review) |
| `services`, `poddisruptionbudgets`, `networkpolicies`, `configmaps` | get, list, watch, create, update, patch, delete | RBAC cannot restrict by label: the operator's own objects are the ones it labels, and a bug could touch another ConfigMap of the namespace |
| `secrets` | `get`, `update`, `delete` with `resourceNames` of the cluster's five Secrets (13.3); `create` | **no `list` and no `watch`**: the operator reads its Secrets uncached by name; `create` cannot be limited by name |
| `events` | create, patch | |
| `leases` | get, create, update | leader election |

**What this allows, said plainly.** The operator **cannot** delete a volume claim, execute a command in a pod, list the Secrets of the namespace through the Secret verbs, or touch another namespace. It **can**, through the StatefulSet and `pods/log`, run any pod in its namespace, mount any Secret of the namespace and read it back from a log, read the logs of every workload there, and delete the cluster's pods. Nothing in RBAC narrows that; the optional `ValidatingAdmissionPolicy` (Th10) narrows a bug or a stolen token, not the operator's own code. The namespace is the operator's trust boundary.

**On deletion of the resource.** A finalizer removes the objects the operator owns **except the volume claims, the Secrets, the CA ConfigMap and the formation record** (they hold or protect the data; a person deletes them). The pods are deleted gracefully (K9). The cluster's data is untouched; creating a `KingresCluster` of the same name in the same namespace adopts it (13.1).

### 16.8 Observability of the operator

The controller's own metrics endpoint, a `/healthz` and `/readyz` for its Deployment, structured logs with a closed set of fields (Th16), Kubernetes events on the resource for every action of 16.3 that changes something, and the conditions. `kingresd`'s own metrics stay at its `/metrics` (the chart's optional ServiceMonitor, section 7). No bundled metrics store ([ADR 0020](../adr/0020-no-bundled-metrics-store.md)).

## 17. Changes to `kingresd`, `kingres-cli`, the image and the contract

The design needs a few changes outside `kingres/deploy` and `kingres/operator`. None is a core patch (ADR 0001). Each has a test and is on both PostgreSQL majors from one source (the control plane is the same Go source for both). Their order is in section 23.

| Id | Change | Why | Needed by |
|---|---|---|---|
| **C1** | `kingres-cli setup token-check`, `setup init`, `setup join` as first-class commands (`node state` exists; the other setup operations are reachable with `api call --secret-header X-Setup-Token=FILE`, F32), with the secrets from files or the environment as the existing commands do (`commands.go:52-53`, `commands_auth.go`); **this reverses a recorded decision**: the setup operations are excluded from the CLI's coverage rule on purpose (`internal/cli/coverage.go`, `reasonSetup`), so the work includes changing that reason and the coverage test, and keeping the password of `initCluster` out of arguments | The standing rule that every REST or operator change is also in `kingres-cli`, and that a person who forms a cluster by hand in a pod should not need `curl`; not a gap in the CLI's reach (`api call` works) | the notes of the chart; section 19 |
| **C2** | Memory and CPU limits of the container: `serverinfo.Resources` reports the smaller of `MemTotal` and the cgroup limit, read from the process's cgroup and every ancestor (additive fields `memory.limitBytes`, `memory.source`, `cpu.limitCores`); the check `exceeds_memory`, the monitor and phase 20's calculator use it. It also changes the meaning of the monitor's memory percentage and applies to any host process with `MemoryMax` or `docker run -m` (12) | F24, F25, K11 | the chart's quota (section 12); phase 20 |
| **C3** | A **medium** change: the peer-address refresh of K3, **off unless the setting `orchestrator` is `kubernetes`** (then every 5 s), from the recorded trust of the instance, including the server's own id, per peer (an unresolved name keeps its recorded addresses), compared as sets, once before the instances start, under the lock of `ApplyTrust`, with one internal notification (`POST /peers/refresh`, no payload, mutual TLS, peers only) that a starting server sends to its peers so that they refresh at once | F16, K3; on every other deployment nothing changes | the first pod that moves |
| **C4** (optional) | A setting `setup-token-file`: the token is read from this file and never made or written by `kingresd` | Replaces the init container's script by a documented mechanism | nothing: the design works without it (13.2) |
| **C5** | The setting `orchestrator` (`none` or `kubernetes`), set by the chart and the operator, with the field `orchestrator` additive in `getThisServer` and `listServers`: **the console's notice, and the default of C3**. It is not the field that says how a server is installed: that is phase 19's `packaging` (`image`, `deb`, `rpm`), which `kingresd` reports as `image` from the image's `KINGRES_PACKAGING` (A2 of 15.1); this phase adds no second field for that fact | the console's notice (section 19), C3 | phase 19's console |
| **C6** (optional) | `kingres-healthcheck` asks over TLS when `KINGRES_TLS_CERT_FILE` is set | F4, for Docker users of TLS | nothing in Kubernetes |
| **C7** | Re-read the REST certificate and key when their files change (`tls.Config.GetCertificate` and a check of the modification time once a minute), no restart | 8.3: a renewed certificate takes effect without a restart | rotation |
| **C8** | The image sets `KINGRES_PACKAGING=image` and documents `KINGRES_INTERNAL_LISTEN` as required for a cluster; `kingres-cli` stays in the image | F7 | C5, phase 19 |
| **C9** (not built here) | Serve the health endpoint before the instance is up (`srv.Serve` before `Resume`, with `/readyz` false until `Resume` has returned), so that a slow recovery is no longer a restart of the container. A change of the start order of the control plane with its own risks (what a request may do before `Resume`); it is **an open technical point**, not part of this phase | F4, K9 | nothing: the startup probe carries the window |

**Settings** (new `kingresd` settings; flag, environment variable and file key as every setting, `config.go`):

| Name | Type | Range | Default | Level | When a change applies |
|---|---|---|---|---|---|
| `peer-address-refresh` (`KINGRES_PEER_ADDRESS_REFRESH`) | duration | 5 s to 1 h, or 0 (off) | **0 (off); 5 s when `orchestrator` is `kubernetes`** | this server's configuration | at the restart of `kingresd` (a start-up setting like the others of its kind); no restart of the instances |
| `orchestrator` (`KINGRES_ORCHESTRATOR`) | string | `none`, `kubernetes` | `none` | this server | at the restart of `kingresd` |
| `setup-token-file` (C4, optional) | path | a file of at least 32 characters, mode 0600 | none | this server | at the restart of `kingresd` |

**REST contract draft** (additive, the next free revision at integration; the conventions of `openapi.yaml`: nullable when unknown, never an invented zero):

```yaml
ServerResources.memory:
  limitBytes: { type: [integer, "null"], format: int64, minimum: 0,
    description: "Added in <next>. The memory limit of the container or cgroup this server runs in; null when there is none." }
  source: { type: string, enum: [host, cgroup],
    description: "Added in <next>. Where totalBytes comes from: the machine or the cgroup limit, whichever is smaller." }
ServerResources.cpu:
  limitCores: { type: [number, "null"], minimum: 0,
    description: "Added in <next>. The CPU quota of the cgroup, in cores; null when there is none." }
Server.orchestrator and ThisServer.orchestrator:
  { type: [string, "null"], enum: [none, kubernetes, null],
    description: "Added in <next>. Whether a Kubernetes controller restarts and reschedules this server's pod. Null for a server that does not report it (an older version)." }
# How a server is installed (deb, rpm, image) is phase 19's field `packaging`; it is not added here.
```

No operation, path, method, role or error code of the public REST contract is added by this phase. The upgrade run's status field `awaitingServer` and the preflight read belong to phase 19's contract (15.1 A3, A4), where phase 21 asks for them; the numbers of the contract revisions and of any problem codes are taken from the integrator's list at the time, and they must take turns with phases 19, 20 and 22 to 24 on `openapi.yaml`. **No migration of the system database** is added and no new task kind in `kingresd`; the one new internal API call is the peer notification of C3 (`POST /peers/refresh`, mutual TLS, peers only). The operator's own work is a set of reconcile steps (16.3) that call existing REST operations.

**Audit, roles.** The operator's calls are audited by `kingresd` as every call is, under the account `k8s_operator` (K14). The roles used are `kingres_admin` (add a server, its own account, the initial settings, the run), `kingres_ops` (drain, remove) and `kingres_readonly` and `kingres_stats` (observation); K-h asks whether `kingres_admin` should be the operator's role at all.

## 18. Building, publishing, signing, versions

**Where the files live** (F29): `kingres/deploy/helm/kingres-cluster/`, `kingres/deploy/helm/kingres-operator/`, `kingres/operator/` (the module), `kingres/deploy/test/` (the local scripts), `kingres/docs/guide/kubernetes.md` (the guide). `kingres/operator` and `kingres/deploy` are new top-level folders below `kingres/`, so the top level of the repository stays upstream's (`repository-layout.md:51`).

**The operator's module and its dependencies** (F28). The module `kingres/operator` has its own `go.mod`, `go.sum` and `DEPENDENCIES.md`, and nothing in `kingres/control-plane/go.mod` changes. The policy is the project's (coding-standards section 3: standard library first, licence compatible with AGPL-3.0, maintained, recorded in an ADR): the new ADR of this phase lists each module with its version, licence and the reason the standard library is not enough. The `formation` package and the REST client are standard library only on purpose, so that the one-shot Job does not carry the controller libraries. For the controller, K-k: `controller-runtime` and `client-go` (Apache-2.0, P11) give the informers, the work queue, the leader election and the conventions that every Kubernetes operator uses, at the price of a large transitive tree that is counted with `go list -m all` before the ADR is accepted; the alternative of a small hand-written controller on the standard library is possible and costs maintenance. The operator module never imports `kingres/control-plane` (its `internal` packages cannot be imported from another module anyway); the REST types are its own and a contract test keeps them honest.

**How it is built without a build service.** The toolchain is the pinned one of `packaging/build/versions.env` and `toolchain.sh` (Go with a checked sha256), extended in the same reviewed way with the pinned `helm`, `kubectl`, `kind` and `kubeconform` binaries (each with its published checksum). `kingres/operator/scripts/build-image.sh` builds the operator image from a snapshot of a revision (the way `build-image.sh` of the server image does): `CGO_ENABLED=0`, `-trimpath`, a fixed `SOURCE_DATE_EPOCH`, a `FROM scratch` image with the CA bundle and a fixed non-root user (10001), no shell, labels like the server image's (`org.opencontainers.image.*`, `org.kingres.version`), for `linux/amd64` and `linux/arm64` (a pure Go binary cross-compiles; the server image does not, K-f). `kingres/deploy/build-charts.sh` runs `helm lint`, renders the golden files, checks the pod specs of the chart and the operator are equal (K12), checks that the chart's `version` and `appVersion` equal the product version of the tree, runs `kubeconform` on the rendered output and `helm package`. Everything runs on a developer's machine.

**Publishing.** After the release pages exist (F30, `releases.md`), by hand and in the same style as the server images (`--password-stdin`, a token never on a command line):

| Artifact | Name | Where |
|---|---|---|
| Server image | `kingres/kingres:<version>-pg18`, `-pg19` | unchanged |
| Operator image | `kingres/operator:<version>` (multi-architecture; **no `latest` tag**: the project's rule is that a cluster names the version, `install.md`) | Docker Hub |
| Cluster chart | `oci://registry-1.docker.io/kingres/kingres-cluster`, tag `<version>` | Docker Hub (P9) |
| Operator chart | `oci://registry-1.docker.io/kingres/kingres-operator`, tag `<version>` | Docker Hub |
| The same files as release assets | `kingres-cluster-<version>.tgz`, `kingres-operator-<version>.tgz`, `kingres-operator-<version>-image.tar.gz` | the release pages, listed in `kingres-SHA256SUMS` |

Four separate repositories, because a Docker Hub repository named like the chart is what `helm push` creates, and the image repository `kingres/kingres` must not hold charts (P9).

**Signed or not (K-l).** The project signs the checksums of a release, not each package or image (F30, `releases.md:130`). The chart and the operator follow the same rule: the release assets above are in `kingres-SHA256SUMS` and in its signed note, and a user checks a chart with `helm pull oci://...`, `sha256sum` and `kingres-verify release verify`, the way a package is checked (`releases.md:115`). Images carry the revision label (`org.opencontainers.image.revision`) and their digests are printed in the release notes. **No new signing tool is added** (no cosign, no Notary, no Helm provenance with a PGP key): each would add a key to manage and a trust root beyond the project's own, which is the owner's decision (K-l), and the images of the server are unsigned today.

**Versioning.** The charts' `version` and `appVersion`, the operator's version and the image tags are all the KingresDB version of the release (`0.4.0`); a chart-only fix is a patch release of the product (`0.4.1`), because the project tags only releases ([releases.md](../dev/releases.md)). The chart's default image tag is `<appVersion>-pg<postgresMajor>`. The operator supports the previous release and its own (15.4). The release script gains a gate: chart, operator and product versions equal, the golden files up to date, the images' labels equal the version (extending `release.sh`; its test `test-release.sh` is extended).

**Architectures.** The server image is amd64 only (F7), so the chart sets `nodeSelector: kubernetes.io/arch: amd64` and says so; the operator image is amd64 and arm64.

## 19. Interfaces: console, `kingres-cli`, roles, audit, alerts, metrics

**Console.** This phase adds no page. The console needs three small changes, all driven by the additive fields of section 17: the Servers page shows `orchestrator` of each server (and phase 19's `packaging`); the memory quota form on the Settings page says whether the server's memory is "the container limit" or "the machine" (`memory.source`) and validates the quota against it (C2); the actions that remove a server or let it leave the cluster show a notice on a server whose `orchestrator` is `kubernetes`: "this cluster is managed by Kubernetes; the pod will join again unless the number of servers is lowered in the resource or the chart". The Upgrade page of phase 19 shows `awaitingServer` for a cluster whose servers run from the image (15.1 A3). Empty, off and error states: a cluster that does not report `orchestrator` (an older server) shows nothing extra; the notices are texts, never a blocked action (the console does not know whether an operator runs).

**`kingres-cli`.** C1 adds `setup state`, `setup token-check`, `setup init` and `setup join` with their tests, their entries in the operator guide and the packaging check; the new fields appear in `server show`, `this-server` and `server list`. A cluster on Kubernetes is used with `kingres-cli` through a port-forward or a Service (`KINGRES_URL`, `KINGRES_CA_FILE` from the ConfigMap `N-ca`, `commands_auth.go`); the guide shows the commands. The custom resource is managed with `kubectl` and `helm`; the CLI does not call the Kubernetes API (it has no client library and gets none, F28).

**Roles.** Unchanged: `kingres_admin`, `kingres_ops`, `kingres_readonly`, `kingres_stats`. The operator's account is `k8s_operator` with `kingres_admin` (K-h). The people who may create or edit a `KingresCluster`, read its Secrets or delete its pods are decided by Kubernetes RBAC, which the guide treats as part of the cluster's trust boundary (Th3, Th11).

**Audit.** Every operation the operator or the Job makes is an ordinary REST call and is in the audit log of `kingresd` under `k8s_operator` (K14); the Kubernetes events and the resource's conditions are the Kubernetes-side record. `kingresd` logs a change of a peer's addresses and the re-application of trust (C3) at info level with the server id and the number of addresses, and no addresses beyond that count.

**Alerts.** No new alert kind in `kingresd`. The operator's conditions (16.2) are its alerts; `AutoFailoverOff` is informational. `versionMismatch`, disk, memory and replication alerts are the existing ones (F19, `monitor/kinds.go`).

**Metrics.** The operator's controller metrics at its own endpoint; `kingresd`'s `/metrics` through the optional ServiceMonitor with the token of `N-metrics`.

## 20. Failure table

What a failure leaves behind, and who repairs it. "Leader" is the manager leader of `kingresd`.

| # | Failure | What happens | What is left, and who acts |
|---|---|---|---|
| 1 | The `kingresd` container crashes, or exits because `Resume` failed (the instance was not up in 2 minutes, F4) | The kubelet restarts the container (the instances stop with it, a crash recovery at the next start if the stop was hard); the entry point runs `-stop-instances` first if `kingresd` exited by itself | The pod returns with the same name and volume; `kingresd` re-adopts or restarts its instances; the pod answers nothing, not even `/healthz`, until `Resume` returns (F4), and is `NotReady` meanwhile; a recovery longer than 2 minutes is a restart loop, which C9 would remove |
| 2 | A pod is deleted (a person, a node drain) | The graceful stop of K9; a new pod with the same name, volume and a new IP | Writes of the groups whose primary ran there pause until it is back, or until `kingresd` fails them over (if enabled); C3 re-applies the trust for the new IP; nothing for the operator to do |
| 3 | A node is lost, network storage | The pod stays `Terminating` or `Unknown` (P3); the operator never force-deletes (R5); the leader marks the server `dead` after 10 s | A manual failover or automatic failover (if enabled) moves the primaries to standbys on other servers (F19). A person confirms the node is gone and applies the guide's procedure (the `out-of-service` taint, or deleting the node object, R5); the pod comes back on another node with the same volume, becomes a standby of what it was, and the cluster is whole again |
| 4 | A node is lost, local storage | The same, but the volume is gone with the node | The server is lost: its id stays in the catalog as `dead`; the standbys on other servers carry the groups; the operator reports `ServerLost` (6, 16.4); a person removes the dead server (`removeServer`, after a hard `failoverServer` for a group whose primary was there) and the operator adds the replacement pod as a new server (the PVC of the lost node is deleted by the person). **If the lost volume held `pki/ca.key` and the escrow was off, the replacement cannot be added** (`addServer` needs the CA, F33) until the key is restored from the person's copy (the guide) |
| 5 | The container is OOM-killed | A hard stop of all instances of the pod; the restart does a crash recovery | The failure the quota computation exists to avoid (section 12); the status shows restarts; raise the limit as a staged change; measurement S3 sets the headroom |
| 6 | The operator is killed or deleted at any step | No pod, instance or failover is affected (K7); the Deployment restarts it | It reads the status, the record and the run's status and continues (16.3, T25); a PDB that was at 0 stays at 0 until the next pass, which is the safe side |
| 7 | The operator is down for a long time | The cluster serves and fails over as before | No scale, no update, no repair of deleted Services, no PDB toggling; a pod deleted by a person returns by the StatefulSet itself |
| 8 | Two operators run | Leader election lets one work; the formation record is create-only | A second `initCluster` cannot be made (K5) |
| 9 | A pod's IP changes and C3 is not in the image, or `orchestrator` is not `kubernetes` | The other servers' `pg_hba.conf` lacks the new address (F16): replication to and from the pod and the node connections of the sharding extension fail until a membership change | This is spike S1's failure and why C3 is a precondition; the chart sets `orchestrator`, and refuses an image that lacks C3 (the version check). With C3 the window is the pod's start plus the notification, or the interval plus the DNS cache if the notification is lost (K3) |
| 10 | The data volume fills | The instance stops accepting writes; the disk alert fires (`monitor/runner.go:90`) | A person raises the claim (section 9: not automated) or drains data away |
| 11 | The volume of a pod is lost but the node lives | The pod starts with an empty volume: `uninitialized` | The formation sees an uninitialized pod while the cluster exists: it is not a formation (13.1 step 2); the catalog still holds the id (F9), so `addServer` is refused with 409; the operator reports `ServerLost` and waits for a person to remove the dead server, then adds the pod. If it was the server with `pki/ca.key` and the escrow was off, see 4 |
| 12 | The formation fails between steps | The record says how far it got; `initCluster` is repeatable and `addServer` of a registered server is refused with 409 and detected | The next pass continues (T4); a `server.add` that failed before registration cleans up (F17/`README.md:856`); one that failed after is repeated with the same token |
| 13 | The pin read from the API server and the pin read over REST differ, or one is missing | `PinMismatch`: nothing is sent to the new server | The cause is investigated by a person (a different pod answers; the log rotated away: the pod is restarted by the operator, since it is uninitialized and empty, which logs the line again) |
| 14 | A person runs `kubectl delete statefulset` | With the default cascade the pods are deleted gracefully, the claims stay (K4) | Recreating the StatefulSet (the chart's `helm upgrade`, the operator's pass) brings the same servers back with their data |
| 15 | The namespace is deleted | The claims are deleted with it (a Kubernetes rule that the chart cannot change) | The data is gone; this is why the guide says: a namespace is not a backup, and phase 22 owns backup |
| 16 | `helm uninstall` | The StatefulSet, Services and the rest are deleted; **the claims and the Secrets of 13.3 stay** (annotated `helm.sh/resource-policy: keep`); the CA ConfigMap and the record stay | A new `helm install` with the same name in the same namespace adopts the cluster (13.1 step 2) |
| 17 | A drain is blocked or fails | The operator stops with `Blocked` and the blockers, or the server stays `draining` (F21) | A person decides: acknowledge, change tables, cancel the drain |
| 18 | The REST certificate expires (before C7) | `kingresd` still serves the old certificate, and clients and the operator refuse it | The renewal is a staged change that restarts the pods (8.3); with C7 no restart. The status shows the days left (`certificateExpiresAt`) and a condition 30 days before |
| 19 | DNS fails in the cluster | Servers cannot resolve each other; leases are not renewed; primaries stop (ADR 0021) | Failover or a stop of writes as for any partition; no data is lost; the pods recover when DNS does |
| 20 | The NetworkPolicy blocks the standby range or 8092 | Replication, a promotion or a join fails | The chart's policy names the range (section 10); a person's own policy must too; test T17 checks a promotion with the policy on |
| 21 | All pods stop and start together (a cluster restart) | `Parallel` creates them at once (R1); each server starts its instances | Test T2 and test T8: no crash recovery after a clean stop; a primary waits for its lease if it fenced itself (F22) and `/readyz` is 503 until then |
| 22 | A node drain of two nodes at once | The PDB allows one pod down | The second eviction waits (R6) |
| 23 | An image pull is rate limited or the registry is down at an update | The image check of 15.2 (manual by default) fails before any server is touched; during a run, a pod that cannot pull is `ImagePullBackOff` | `ImageCheckFailed`, nothing changed; or the run pauses (P19D section 12) and the operator reports; no rollback (F26) |
| 24 | The name of the release or the namespace is too long | The chart refuses to render; the CRD's CEL rule refuses to create | A shorter name (K2) |
| 25 | The Kubernetes version is older than the supported one | Fields the chart uses are unknown to the API server | The chart's `kubeVersion` constraint refuses the install (P8, K-d) |
| 26 | Someone sets `replicas` of the StatefulSet by hand | A pod disappears without a drain, or an unexpected pod appears | R4: the volume is kept and the identity is stable; the operator sets the count back; the chart alone leaves it to the person, with the notes' warning |
| 27 | The CA key is lost (the claim of the server that created the cluster, or a change of the manager leader, with the escrow off) | `renewServerCertificates`, `revokeServerCertificates`, `addServer`, `joinCluster` and `removeServer` fail with `certificateAuthorityUnavailable` (F33) | Servers keep working until their certificates expire (up to a year); a person restores `pki/ca.key` from the copy the guide asked for; without a copy the cluster cannot be repaired in place. The status shows `CaKeyNotEscrowed` from the start so that this is not a surprise |
| 28 | A scale-up or a re-add is wanted while the cluster state is `mixed` | `server.add` is refused during an upgrade run (F27) | The operator holds the scale and resumes it after the final check (16.4); a chart user waits |

## 21. Tests

All run on a developer's machine, on a local Kubernetes (kind; k3d once, to show that nothing depends on kind), on **both majors** (the image of 18 and of 19), from the scripts in `kingres/deploy/test/` and `kingres/operator`. No hosted CI (F29). The Kubernetes versions of the matrix are the oldest and the newest supported (K-d). Cluster tests of the whole thing need roughly three pods of 2 GiB and a few GiB for the kind nodes and the images; the project's rules for the shared machine (free space on `C:` and in WSL, cleaning scratch areas, one heavy run at a time) apply, and the scripts check the free space first.

**Unit and generated-output tests** (no cluster):

- The chart: `helm lint`, `helm template` against golden files for a set of values (defaults, one server, five servers, TLS by cert-manager, TLS by a Secret, the entry point on, `required` anti-affinity, a long name, `managedBy: operator`), and a check that every rule of the template that refuses (no TLS, no `existingSecret`, a name over 63 characters, a changed `postgresMajor`, a mutable image tag, two servers without the flag, a memory limit below the minimum) fails with its message. `kubeconform` on the rendered files. A test of the `values.schema.json`.
- The operator: the builder (the objects for a resource), the golden **equality of the chart's and the operator's pod spec** (K12, T29), the closed table against `openapi.yaml` (K1, T20), including that the client refuses any address that is not a derived pod name and any Secret key the schema does not define (Th11), the derivation of the token against fixed vectors shared with a shell test of the init container's script (T15), the status computation, the CEL rules and the schema against a test API server (`envtest`: the controller against a test API server and a fake `kingresd`, the roadmap's task 14), the formation procedure against a fake `kingresd` (an `httptest` server that implements the setup, the server, the drain and the task operations with the answers of `openapi.yaml`) and a fake Kubernetes API, with a fault injected at **every** step (a kill at each step of the table in 16.3, T4, T25), the redaction of secrets in logs, events and status (T19).
- `kingresd` changes: C2 with fake cgroup v1 and v2 files and a host without a limit; C3 with a resolver that changes its answer (the multi-process `clustertest` with an address that changes, both majors); C5, C7; a test in `internal/setup` that freezes the acceptance of a pre-written token file (T15); the contract tests for the additive fields; the CLI tests for C1.

**Cluster tests on kind** (each is a script that creates its own cluster, runs, and removes it):

| Id | What it does and checks | Rule or fact |
|---|---|---|
| T1 | Delete a pod; it returns with a new IP; **without C3** (or with `orchestrator` not `kubernetes`) replication and node connections fail (spike S1, recorded), **with C3** they recover; the window is measured with the notification and with the notification dropped (the interval plus the DNS cache); one peer whose name does not resolve (a pod being rescheduled, a dead server on lost storage) does not stop the refresh for the others; a server that is pending in a `server.add` keeps its addresses; the refresh runs under the lock of `ApplyTrust` while a `server.add` runs; **on a cluster that is not on Kubernetes the loop does not run and the behaviour is unchanged** | K3, F16 |
| T2 | Stop and start all pods; exit codes 0; no instance went through crash recovery; the formation record and the state unchanged; **the name of a terminating pod is resolved from another pod during its grace period** (P2 is uncertain; if the name disappears, C3's refresh must have kept the recorded addresses) | K9, F1 |
| T3 | The id of each pod is its name and resolves from every other pod; the headless Service answers for a not-ready pod and for a terminating one | K2, P1, P2 |
| T4 | Form a cluster of three with the operator (and with the chart's Job) killed at each step; the result is one cluster of three live servers every time | K5, K7 |
| T5 | Delete the resource or the record's owner after the formation and recreate it; no second `initCluster`, adoption by `clusterId`; with the record present and empty pods: `FormationRecordedButPodsEmpty` | K5, Th12 |
| T6 | Scale down by drain with data in a sharded database: no row lost, the claim kept, the server out of the catalog before `replicas` is lowered; scale up reuses the claim and joins; a `kubectl scale` by hand is set back by the operator and is recoverable with the chart | K4, R4 |
| T7 | **Only once phase 19's image variant exists (15.1):** an update with the run in the order it names (the manager leader's server last), under a write load, both majors, with the confirmations passed through and a missing one refused (T35); the manual image check, and the `Pod` mode with its admission policy; a bad image tag; a pod that does not start pauses the run; a scale-up during the window is held. The chart's manual path | section 15, K8 |
| T8 | A cold start of all pods with `OrderedReady` and with `Parallel` (the experiment that decides whether R1 is a real deadlock) | R1 |
| T9 | A parallel hash join that needs more than 64 MiB of dynamic shared memory succeeds in the pod | 8.5, P5 |
| T10 | The memory limit is read as the server's memory (C2); a quota above it is refused; the computed quota is applied; a stress run stays under the limit with the measured headroom (S3) | K11, F24 |
| T11 | The pod is admitted in a namespace that enforces the "restricted" Pod Security Standard; a NetworkPolicy that is enforced (a CNI that enforces it: Calico or Cilium on kind, since the default may not) | 8.4, 10 |
| T12 | Storage: the pod starts on the default provisioner and on a block class; a volume that ignores `fsGroup` gives the documented failure; the claim expansion procedure | section 9 |
| T13 | Publication to a local registry (`registry:2`): `helm push`, `helm pull`, the digest check, `kingres-verify release verify` of the chart file; the real Docker Hub is a recorded manual run before the release | section 18, P9 |
| T14 | REST certificate rotation: with C7 no restart; without, the staged change | 8.3 |
| T15 | Token derivation vectors, a pre-written token accepted and kept across restarts, a short file replaced | 13.2, F6 |
| T16 | Plain HTTP is not served on 8091; a wrong name or CA is refused; the console works through `N-console` with and without `sessionAffinity` | K6, F23 |
| T17 | A pod in another namespace and one in the same namespace without the labels reach none of 8091, 8092, 5432; the selectors that are allowed do; a promotion works with the policy on | Th2, Th4, section 10 |
| T18 | RBAC, **only what can honestly be claimed**: `kubectl auth can-i` as each service account: the operator cannot delete or patch a claim, cannot `exec`, cannot `list` or `watch` Secrets, cannot `get` a Secret outside the cluster's five names, cannot create pods (default), has no cluster-wide verb; another service account cannot read the cluster's Secrets; the formation Job's account is gone after the Job. **No test claims that the operator cannot read a Secret through a pod it can run (Th10):** a test shows that it can, and that the optional admission policy refuses a StatefulSet that mounts another Secret | Th3, Th10 |
| T19 | Secrets not in any log, event, status, or the Helm notes of a whole scenario; `PinMismatch` with an impostor in front of the new pod's 8092 (a TCP proxy with another certificate): `addServer` is refused and the token was not sent; the rotation of the operator's password | K6, Th5, Th9, Th16 |
| T21 | Kill the pod of a primary with the operator running: the operator only waits | K1 |
| T24 | Delete the operator's Deployment during a write load and a pod kill | K7 |
| T26 | A memory-limit change is staged and applied only when approved | K8 |
| T27 | A crash recovery of less than 2 minutes (a large write load, then a hard kill of the container): nothing restarts the pod and the startup probe waits; a recovery longer than `Resume`'s 2 minutes is recorded: `kingresd` exits and the kubelet restarts it, and the test reports how often and how long (the case C9 would remove) | K9, F4 |
| T30 | The chart alone starts no controller; an operator installed later does not touch an unlabelled cluster | K13 |
| T31 | The audit log of `kingresd` shows the operator's actions under `k8s_operator` | K14 |
| T33 | A kill between the creation of the formation record and `initCluster`, and a refusal of `initCluster` with nothing done: the next pass resumes the call on pod 0; with the record `Complete` and empty pods it stops | K5, 13.1 |
| T34 | A decrease of `servers` by more than one is refused by the chart (against the live StatefulSet) and by the CRD; by one it goes through the drain | R4 |
| T35 | An approval with a missing confirmation (backup, outage of a group, typed version) is not started and says which; the confirmations the person wrote reach the run unchanged | K8, 15.1 A4 |
| T36 | The CA key escrow (if K-n is yes): switched on at the formation, `complete` before the record is `Complete`; pod 0's claim is lost and a new server can still be added; with it off, the status shows `CaKeyNotEscrowed` and `addServer` fails after the loss | F33, failure 27 |
| T19a | The owner check and the pin: a pod named like an expected pod but not owned by the StatefulSet is refused and no token is sent to it; the two pins differ or one is missing: `PinMismatch` | Th5, Th13 |
| T22 | A cluster name whose longest server id exceeds 63 characters is refused by the chart at render and by the CEL rule of the CRD (with `envtest`) | K2, failure 24 |
| T23 | Every scenario of the operator and of the chart ends by listing the volume claims: none was deleted or patched | K4 |
| T28 | A change of `postgresMajor` is refused by the chart on `helm upgrade` and by the CRD; a target version lower than a running server's is refused | K10 |
| T32 | A kind worker node is stopped: the pod stays `Terminating`, the operator does not force-delete, the failover (manual, then automatic) works, the node returns | R5 |

T20, T25 and T29 are the unit tests named above (the closed table, the fault at every step, the equal pod specs).

**Documentation tests.** The commands of `guide/kubernetes.md` are run by `test-guide-kubernetes.sh` on kind, so that the guide cannot drift.

## 22. Measurements and spikes

Numbers in this design are starting values until these are done; each is a spike that comes before the step that depends on it (section 23).

| Id | Question | Result decides |
|---|---|---|
| S1 | Does a rebuilt pod break replication and node connections on the unchanged image? How long does it take for the symptoms to show? | whether C3 is a precondition (K3) |
| S2 | How long does the stop take for a pod with a large shared buffers and a checkpoint to write (the 135 s bound of F1)? | the default `terminationGracePeriodSeconds` (180) |
| S3 | How much memory does a pod use at the quota of section 12 under a mixed read and write load and under a parallel query load, with an instance count of 2 and 3? | the factor 0.5 and the headroom; phase 20's ceiling |
| S4 | How long do the formation of three servers and the addition of a fourth take on kind? | the Job's deadline and the test timeouts |
| S5 | How long does a cold start of all pods take, and does `OrderedReady` deadlock? | R1 |
| S6 | The operator's memory and CPU at rest with ten resources | its default requests |
| S7 | The size of the operator image and the module count of the controller libraries (`go list -m all`) | K-k |
| S8 | The memory and disk a kind run of the tests needs on the developer's machine, and the time of each test | the lanes and the order of the tests |
| S9 | The write pause of a primary pod's restart (shared with phase 19's decision U3) | the guide's statement about evictions (R6) |

## 23. Build order

Each step ends with what it delivers and how it is verified; none starts before the one it depends on is verified. The standing rules of the project apply to every step (test only what changed after a fix, a document and a work-log entry for every step, no push without the owner's remote).

1. **The design, reviewed, and the ADRs.** This document, an independent review of its facts and its security, the owner's answers (section 24), and the ADRs: one pod is one server and the operator is not an authority (K1 to K7); the formation by a seeded token and a pin read through two channels (section 13); the operator module and its dependencies (K-k); the publication and signing of the chart and the operator (K-l). Verified by the review's list being answered.
2. **Spikes S1, S2, S5, S8 and test T8** on kind with hand-written manifests of the unchanged image. Delivers the evidence that fixes K3, R1 and K9 and the skeleton of `kingres/deploy/test/`. No product code.
3. **C3 (peer address refresh)** in `kingresd`, with its test (T1's unit and multi-process form) and the guide's note. Both majors. A release of its own is possible: it helps every deployment whose addresses change.
4. **C2, C5 and C8** (memory limit, `orchestrator`, the image's `KINGRES_PACKAGING`, which is phase 19's field): the additive contract revision (taking its turn on `openapi.yaml` with phases 19, 20 and 22 to 24), the console's three small changes, the CLI's display. **Meets phase 20**: its calculator and ADR 0049 take `serverinfo`'s new function; the two phases agree on the field names before either merges.
5. **C1** (the CLI's setup commands), with tests and documentation.
6. **The operator module's first part:** `internal/formation`, `internal/kingres` (the closed table), the fake `kingresd` and the fake Kubernetes API, the `form` command, `build-image.sh` of the operator image. No controller. Verified by the fault-at-every-step unit tests (T4, T15, T19, T20).
7. **The chart `kingres-cluster`** (part 1 of the roadmap): templates, values schema, golden tests, the init container, the formation Job, NOTES, the tests T1 to T6 (the manual scale-down), T9 to T12, T15 to T19a, T22, T23, T28, T32, T33 (the Job's resume), T34 and T36 (the Job's escrow) on both majors. Verified by the matrix on the oldest and newest Kubernetes of K-d.
8. **C7** (REST certificate reload) and its test, before the first release that offers certificate rotation without a restart.
9. **Documentation of part 1:** `guide/kubernetes.md` (install, TLS, storage, the network, memory, the limits of a chart alone, scale-down and updates by hand, the force-delete after a node loss), the install guide's section, the wiki; `test-guide-kubernetes.sh`.
10. **Publication machinery:** `build-charts.sh`, the extension of `release.sh` and its test, the steps for the images and charts of `releases.md`, a recorded manual run against Docker Hub (T13).
11. **The operator's second part:** the CRD and CEL rules, the builders (K12), the controller: objects, TLS, form and adopt, observe and status, with `envtest` and the kind tests of T4, T5, T21, T24, T25, T30, T31, T33 and T36.
12. **Scale, rejoin and the PodDisruptionBudget toggle**, T6 with the operator.
13. **Update:** staged changes, the approval with the confirmations, the integration with phase 19's run, T7 and T35. **Depends on A1 to A4 of 15.1 being accepted by the phase 19 owner and built (K-q)**; if phase 19 is late the operator is released without update and says so, and the chart's manual path remains.
14. **Hardening and the independent security review** of the formation, the RBAC and the Secrets (the threat list is the review's input), the rotation of the operator's password, T18, T19, T26, T27 and T34 with the operator.
15. **Documentation of part 2, the wiki, the CHANGELOG, the release.**

**Later increments, not in this phase:** volume expansion by the operator, per-pod REST certificates by a CSI driver, databases and roles as resources (K-g), an arm64 server image (K-f), a graceful switchover before an eviction, a WAL volume (section 24), a managed backup (phase 22).

**Where it must take turns with others.** `openapi.yaml` and its contract revision numbers (with phases 19, 20, 22 to 24: the additive fields of C2 and C5 and phase 19's `awaitingServer` and preflight); `config.go`'s settings table (phase 20 and others add settings); `serverinfo` (phase 20's calculator); the `Dockerfile` and `release.sh` (phases 16 and 19 work in `packaging/`); `kingres-cli`'s command table (every phase adds commands); the ADR and documentation indexes. There is **no migration of the system database** in this phase, so it takes no migration number.

## 24. Open points and questions

### Decided in this design, so that the owner need not decide them

- `OnDelete` and `Parallel` (R1, R2), `Retain` (R3), the PDB toggle with a bound (R6), no force-delete (R5), no webhook, no `pods/exec`, no `pods/create` by default, no `list` or `watch` on Secrets, one Secret per purpose, no secret in a pod's environment except the metrics token.
- The pin is read through two channels, A weighing more; `allowUnpinned` is not offered anywhere.
- One REST certificate per cluster (8.3), with the reasoning and the alternative.
- The operator's CRD validates by CEL, not by a webhook.
- C3 (the peer refresh) is off outside Kubernetes. A serve-before-resume change of the start order (C9) is an engineering decision of its own and is not part of this phase, so it is not put to the owner here.
- One cluster per namespace, with the fixed headless Service name.

### Open for the owner (also in the questions file)

| Id | Question | Recommendation |
|---|---|---|
| K-a | The order of the parts and whether the chart ships before the operator | the chart first, because it is small, useful alone, and the operator builds on its objects |
| K-b | The release that carries phase 21, whether C3 goes earlier as a fix, and that the operator's update waits for K-q | everything after 0.3.0 (C3 is medium-sized and only useful on Kubernetes); the operator's update after K-q |
| K-c | Confirm once that one pod is one server with several instances inside | confirm: the code settles it, and it means a pod is sized for the worst case after a failover |
| K-d | Which Kubernetes versions and distributions are supported and tested (the claim retention field is beta below 1.32) | the three newest minor versions at the release, tested on the oldest and the newest on kind, plus one run on k3d |
| K-e | How clients reach the cluster from outside | Services only |
| K-f | An arm64 image | the operator image for both, the server image amd64 only |
| K-g | Whether the first operator manages databases and roles as resources | no |
| K-h | Whether the operator's account holds `kingres_admin`, weighed against what the operator can really read (Th10) | yes for the first version, with the narrower role as the next step |
| K-i | Whether automatic failover is switched on by the chart and the operator | no |
| K-j | The API group's domain | the owner names the domain |
| K-k | The operator's libraries | controller-runtime and client-go in the separate module |
| K-l | Signing the chart and the operator image | signed checksums only |
| K-m | The approval of an update and the confirmations it carries (no automatic mode in the first release) | approval with the confirmations passed through; no automatic mode |
| K-n | Whether the CA key escrow is switched on when the cluster is formed | yes, switched on at the formation |
| K-o | Whether the chart alone may depend on the operator image for its formation Job | yes |
| K-p | The platforms and shapes left out of the first version (OpenShift's uid assignment, an arm64 server, an IPv6-only cluster, more than one cluster per namespace, a per-pod REST certificate) | accept the list |
| K-q | Whether phase 19's console upgrade may also upgrade a cluster that runs from the container image (reversing its Q5), which is what the operator's update needs | yes, for a cluster whose servers all run from the image |

### Technical points still open (they do not need the owner)

- **The WAL volume of phase 20** (a second claim mounted at the fixed WAL root, ADR 0051, which supersedes ADR 0050; decision M10 of that phase): the interplay is described in section 9; the claim template and the value are added with phase 20's build.
- **Everything marked [Needs verification]:** P1 to P11 and the tests that settle them (T3, T8, T9, T10, T11, T12, T13, T14); C2's behaviour on cgroup v1 and v2 hosts; whether `updateRole` of one's own password is allowed to a `kingres_admin` session (16.5); whether the console works behind a round-robin Service without affinity (T16); whether a clean stop leaves a primary that starts without a majority (T8); whether the optional image-check pod and its admission policy of 15.2 work as designed (T7); whether a StatefulSet admission policy can restrict the operator as Th10 describes; whether the Endpoints keep a terminating pod's name (T2, T3); the out-of-service taint procedure (T32); the exact number of modules of the controller libraries (S7).
- **The phase 19 interface** (15.1 A1 to A4): A1 reverses an open recommendation of the phase 19 design (Q5); it is asked of the owner as K-q. Until it is answered the operator does not upgrade.
- **C9** (serve `/healthz` before the instance is up): not built here; the startup probe carries the window and a recovery over 2 minutes restarts the container (F4, T27).
- **IPv4 only.** `KINGRES_LISTEN=0.0.0.0` and `KINGRES_PG_LISTEN=0.0.0.0` are IPv4 listeners; the chart supports IPv4 and dual-stack clusters with IPv4 listeners (`resolveCIDRs` handles both families) and not an IPv6-only cluster.
- **The CRD upgrade path**: Helm does not upgrade the `crds/` directory; section 15.4 ships the CRD as a template and documents the manual `kubectl apply`.
- **Pre-pulling images at a node** for faster restarts is not offered (a DaemonSet would be another object that runs on every node); the manual image check of 15.2 (or its opt-in pod) pulls the image onto the nodes that host servers.
