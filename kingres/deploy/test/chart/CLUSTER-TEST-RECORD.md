<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Record of the first cluster tests of phase 21 (2026-12-01)

Plan: [CLUSTER-TEST-PLAN.md](CLUSTER-TEST-PLAN.md). Tools and digests: [TOOLS.md](TOOLS.md).

**Run on:** kind v0.33.0, Kubernetes 1.35.8 and 1.37.0 (one control-plane node, the default CNI kindnet, local-path storage), kubectl 1.37.3, helm 3.22.1; the operator image built from the branch (`FROM scratch`, amd64, the Dockerfile of `kingres/operator`) from commit `c393b6f1aa`; the server images are the **released 0.2.0 images** (`kingres/kingres:0.2.0-pg18` and `-pg19`) loaded under the tag `0.3.0-pg<major>`. They do not hold K21-C2, C3, C7 and C10, so the tests that need those are not in this record. Free space on `C:` was 54 GB before and 52 GB after. Every cluster and every image of the run was removed by name at the end.

## Result by test (operator mode unless it says chart)

| Test | pg18 | pg19 | Evidence and time |
|---|---|---|---|
| Formation (operator), one operator kill during it | 1.35: pass, 1.37: pass | 1.35: pass, 1.37: pass | Ready in 60 to 77 s with the operator killed at `Initiating`; `initCluster` accepted once, `createRole k8s_operator` 201 once, `addServer` twice (kdb-0 log) |
| Formation (chart, the Job) | pass (1.35) | not run | the Job completed in 30 s; three servers live; the hook account, role and binding gone after the Job; `helm upgrade --set servers=4` joined server 3 in 18 s; `helm uninstall` left the four claims and the Secrets |
| Ready and Degraded | pass | pass | Ready when every server is live and every pod ready; with a node cordoned and pod 2 deleted: Degraded at +4 s, server `dead` at +25 to +35 s |
| Scale-up (join) | pass, 22 to 56 s | pass, 41 to 55 s | one `addServer` per new server, also with the operator killed at +8 s; no PinMismatch after the fixes D5 to D7 |
| Scale-down (drain, removal, replicas lowered after) | pass, 12 to 27 s | pass, 32 to 46 s | operator killed at +8 s: one `removeServer`, no second; the claim of the removed server stays |
| PDB toggle | pass | pass | `maxUnavailable` 1 -> 0 when a server is `dead`, back to 1 after it is back (1.35: 148 s, 1.37: 127 to 159 s with 90 s of outage) |
| Finalizer | pass | pass | StatefulSet, Services, PDB, network policy, account and Ingress removed within 1 s of the delete; pods terminate with the StatefulSet; claims, the Secrets, the CA ConfigMap and the formation record stay |
| Adoption after a delete and a new resource | pass (no second `initCluster`; Degraded because the old catalog held a fourth server, D11) | pass | `Complete` record, no second `initCluster`, Ready in 13 s (pg19, three servers) |
| One cluster per namespace | pass | pass | the second resource is `Blocked` `NamespaceInUse` and has no object; deleting it touched nothing of the first |
| The Ingress without the right on Ingresses | pass | not run | `ConsoleBlocked` `NotAllowed` naming `ingress.enabled=true`; the pass goes on (a scale-down finishes) |
| The Ingress with the right | pass | not run | made after the formation with the nginx preset and `<name>-ca-bundle` (public CA only) |
| CRD rules on a real API server | pass (1.35) | | servers 2, memory minimum, major 17, version `latest`, ingress without ranges, `0.0.0.0/0`, immutable major: all refused; certManager without an issuer was accepted (D12, fixed) |
| TLS of the REST port (operator mode) | pass | | the CA of `<name>-ca` verifies; a wrong name and no CA are refused; plain HTTP gets 400 |
| T26 memory change is staged | pass | | template 3Gi, the pods 2Gi, no pod restarted; `RestartRequired` was not set (D13, fixed) |
| T31 audit | pass | | every request of the operator is under `k8s_operator`, only `listServers`, `listAlerts`, `getRebalanceStatus`, `getFailoverStatus`, `getClusterSettings`, `getCaEscrow` in steady state |

## Not run (and why)

T1, T10, T14, T27 and T37 (the ingress controllers, the eleven sign-ins, the trusted proxies) need the server image of this branch (K21-C2, C3, C7, C10). The spikes S1, S2, S5, S8, the Pod Security "restricted" admission (T11), a CNI that enforces network policy (T11, T17), storage classes (T12), k3d and Traefik, T24 and T25 at every step (one kill was made at each of formation, scale-up and scale-down), T30, T32, T36, T4 and T33 for the Job. The operator image build script (`build-image.sh`) was not run: it needs the whole repository tree for its version file; the image was made from the same binary and Dockerfile by hand.

## Defects found by these runs (each fixed on the branch with a test)

D1 the operator watched its own namespace without a Role there (the cache never synced); D2 the operator's account was made in two calls and kingresd refuses the second on PostgreSQL 16 and later; D3 a scale-down of a cluster without distributed tables got 409 `nothing_to_rebalance` and never ended; D4 a standby that is still being built showed as `Blocked`; D5 a join under way was read as a PinMismatch; D6 a terminating pod was read as a PinMismatch; D7 a re-added server shows the certificate of the cluster it left for 10 to 20 s (a kingresd finding, see below), so differing pins of a pod younger than two minutes are waited for; D8 an Ingress asked for without the right blocked the whole resource with a text about Secrets; D9 the chart gave no `delete` on the StatefulSet, so the finalizer could never finish; D10 `Formed` stayed False after an adoption; D11 a catalog server without a pod showed as `Scaling` with no word; D12 the CRD accepted certManager without an issuer; D13 `RestartRequired` was never set.

**For kingresd (not changed here, needs the PostgreSQL tests):** (a) `setRoleClusterRoles` fails with `role "kingres_admin" is a member of role "<name>"` for a role that `createRole` made without cluster roles, on PostgreSQL 18 (the creator is made a member of the new role and the grant is a circle); `createRole` with `clusterRoles` works. (b) A server whose volume holds the certificate of a cluster it left shows that certificate in `internalFingerprint` and on its internal API until it has reset itself, while its log shows the new bootstrap certificate.

# Second round (2026-12-01): images built from the branch

**Images.** Built from `git archive` of the branch (the full tree) with the real scripts, `KINGRES_IMAGE_JOBS=8`, one Docker build at a time, no prune. The server image is of commit `aeee4f2b92`, the final operator image of `7b15b24002`.

- Server image pg18: `packaging/docker/build-image.sh --context <tree> --tag kingres/kingres:0.3.0-pg18`, 399 s, 322 MB, image id `sha256:e4b000c01ccc9034b76df9624ae92d5d3ca63a83c5b93e3cab574fd5edeb59be`, label `org.opencontainers.image.revision=aeee4f2b927f8fa2cfc5704c75b815daecffe0f1`.
- Server image pg19: **not a build of the branch.** The branch is on `kingres-18`; the tree of PostgreSQL 19 is on `kingres-19`. The pg19 image is the released `kingres/kingres:0.2.0-pg19` with the `kingresd`, `kingres-cli`, entrypoint and health check of the pg18 branch image copied over it (`FROM 0.2.0-pg19` and `COPY --from=`), id `sha256:d2af53fb591d07d14c610f5b1dd7a5033aaf6b17fdb21f7eaad7e5c5042715fc`. `kingresd` is the same Go program for both majors, so this proves the program with a real PostgreSQL 19, not the packaging of 19.
- Operator image: `operator/scripts/build-image.sh --context <tree> --arch amd64`; the first build `sha256:80d008415b9b561eb10bb2cc4906467d2319ebb7375232845cf013cf9f259c99`, the final build (after the fixes of this round) `sha256:c1846edce8919d9dbde54fe50c38ed409a45a7aa603e6e6c84cff078fcc62ef7`.

**Platforms.** kind v0.33.0 with Kubernetes 1.35.8 (one node) and 1.37.0 (one control plane and three workers); k3d v5.9.0 with k3s v1.35.5 and its Traefik 3.6.13. Free space on `C:` was 52 to 54 GB all through.

## Results

| Test | Result | Evidence and time |
|---|---|---|
| T1 a pod gets a new address | pass (pg18, 1.35) | kdb-1 was Ready 15 s after the delete with a new IP; the two others logged "the addresses of a peer changed" within 1 s of it; no alert; no `hba-reload-pending` marker left |
| T10 the memory limit is the memory of the server | pass | `/this-server/resources` gives `totalBytes` 2147483648 (the 2Gi limit) on a node of 31 GB; the 0.2.0 image gave the node's |
| T14 the certificate is reloaded without a restart | pass | the leaf renewed by a change of `tls.extraDnsNames`; the served certificate changed 40 s after the change, same pod uid, restart count 0 |
| T27 the start of a pod | pass | a pod Ready 8 to 15 s after its start; all three pods deleted at once: all Ready 8 s after the old ones were gone |
| T2, S2, S5 stop and start of all pods | pass (pg19) | the three old pods were gone 11 s after the delete, with no crash recovery (0 lines of "not properly shut down" in the new logs, restarts 0); the cold start with `Parallel` was Ready in 19 s in all |
| T11 Pod Security "restricted" | pass | the namespace enforced `restricted:latest`; a privileged control pod was refused; kdb-2 was re-created and Ready after 14 s under it |
| T17 the network policy | pass | kindnet enforces (positive control: a pod reaches kube-dns). From another namespace and from a pod without labels none of 8091, 8092, 5432 is reached; with `clientSelectors app=web` only that pod reaches 5432, with a `consoleSelectors` namespace only that namespace reaches 8091; 8092 never; the probes kept working |
| T37 ingress-nginx (pg18 and pg19, kind) | pass | 44 wrong sign-ins from 11 pods: with a proxy list that does not hold the controller, 30 are 401 and 14 are 429 (all clients share the address of the controller); with the controller `/32` all 44 are 401 and `clientAddress` is the pod of the client; a forged `X-Forwarded-For` sent straight to a server is ignored, and one sent through the controller is overwritten by it; the backend is verified (`proxy-ssl-verify on` with `<name>-ca-bundle`) and the sign-ins pass through it |
| T37 Traefik (pg18, k3d) | pass after D14 | the same 44 sign-ins: 44 x 401, no 429, `clientAddress` of each pod; a `ServersTransport` with `rootCAsSecrets` verifies the backend |
| The Ingress is absent until the formation is complete (pg19) | pass | the Ingress appeared after `formation=Complete`; the poll saw it absent through `Initiating` |
| T24 and T25 the operator killed | pass (pg18, 1.35) | formation killed every 20 s: 7 kills, Ready in 143 s; scale-up 2 kills, 41 s; scale-down 4 kills, 99 s; `initCluster` 1, `createRole` 1, `addServer` 2 then 3 in all, `removeServer` 1. A kill every 3 s livelocks (a new pod waits up to 15 s for the lease), so 20 s is the shortest useful interval |
| T4 and T33 the Job killed (chart) | pass | four forced kills of the Job pod during the formation: the Job ended `BackoffLimitExceeded`, the release `failed`, the record `Initiating`; `helm upgrade` resumed in 19 s: `initCluster` 1, `createRole` 1, `addServer` 2 |
| T5 the record kept and the pods empty | pass | the Job stopped with `FormationRecordedButPodsEmpty` and sent nothing |
| T30 the chart and the operator | pass | the chart alone started no controller; an operator told to manage the chart-made cluster went `Blocked` `ObjectNotManaged` (ServiceAccount `rel`), changed nothing of it, and deleting the resource left the objects of the chart |
| T32 a stopped node | pass (1.37, three workers) | `docker stop` of the node of kdb-1: server `dead` at +52 s, `Degraded`, PDB 0; the pod stayed (the node controller set its deletion timestamp at about +5 min, nothing force-deleted it); after the node was started the cluster was Ready with three live servers 39 s later |
| T36 the escrow | pass | `CaKeyEscrowPending` during the formation, none (complete) when Ready |
| S8 what a run needs | | kind nodes at rest: control plane 0.35 to 0.85 GB, workers 0.35 to 0.45 GB; a formation of three servers 58 to 143 s |
| Kubernetes 1.37.0 with the branch images | pass | pg19: Ready 73 s (one kill), scale-up 55 s, scale-down 25 s, finalizer 1 s; pg18 on the same cluster: scale-up 24 s, scale-down 47 s |

## Not possible locally, or not done

- T12 storage classes (a block class, a volume that ignores `fsGroup`): kind and k3d have only the local-path provisioner. The loss of the volume of pod 0 and the failover of the map group by a person (T36): not run. S1 (the symptoms of a new address without K21-C3): not repeated. T7 and T35 (the upgrade) wait for phase 19. Cilium (cilium-cli v0.20.3 is fetched and verified): not needed, kindnet enforces policy.
- The pg19 image is an overlay (above); the packaging of pg19 of the branch needs the tree of `kingres-19`.

## Defects of this round (each fixed with a unit test first)

D14 (found on k3d): Traefik reads the scheme of the backend, the sticky cookie and the servers transport from the **Service**, not from the Ingress; with them on the Ingress Traefik spoke plain HTTP to the pods ("client sent an HTTP request to an HTTPS server", HTTP 400 and exit 92). Fixed in the chart (the console Service carries them) and in the operator (`ConsoleService`; an annotation of the resource that starts with `traefik.ingress.kubernetes.io/service.` goes to the Service); the annotations are now part of the hash of a Service, so an existing Service is updated. Tests: `TestIngressAndServiceEqualTheChartForTraefik` (against the chart golden), `TestTraefikPresetAnnotatesTheExistingConsoleService`.

Finalizer (asked for): a forbidden delete keeps the finalizer and raises the event `CleanupForbidden` that says what to do (`TestCleanupForbiddenKeepsTheFinalizerAndSaysWhatToDo`). When the Role itself is gone with the namespace nothing can be written, not even an event, and the operator cannot remove its own finalizer, so no behaviour can be safer there; the order of deletion and the manual patch are in the README of the operator, the chart README and the guide.

# Third review (2026-12-01): the one run that tests could not show

The fixes of the third review are unit, render and golden tested, except that the formation Job really deletes the Ingress that an earlier upgrade made (M3): the rights of its role, the call to the API and the hook semantics of Helm. One short run on kind 1.35.8 with the chart, the released 0.2.0 pg18 server image and the operator image built by `operator/scripts/build-image.sh` from the tip of that review (`sha256:35f038b1766551072bb94e0d0fc9a5877d4de2b78f7a5778f9b7de7eb6e6995e`):

| Case | Result |
|---|---|
| install with the console Ingress on (preset nginx) | the Ingress `rel-console` exists, with the hook annotation, after the formation (34 s) |
| `helm upgrade` with the console Ingress off | the Job logs `removed [Ingress rel-console] (ingress.console.enabled is false)`; no Ingress is left; the cluster API has no Traefik, and the 404 of the Middleware is not an error |
| an Ingress of the same name made by hand (no labels, no hook annotation), then the upgrade with the Ingress off | it is left alone |

The cluster and the images were deleted by name afterwards.

# Fourth review (2026-12-01): the Traefik Middleware, on k3d

One short run on k3d v5.9.0 (k3s 1.35.5, Traefik 3.6.13) with the released 0.2.0 pg18 server image and the operator image built by `operator/scripts/build-image.sh` from commit `6f90049a82` (`sha256:a21a06fa03c7ade1ce293d56a0698a75f999d0ea5f756da50bea80565daa5126`). Operator mode, preset traefik, `allowedSourceRanges` the address of the pod `c1` only (`/32`), `trustedProxyRanges` the Traefik pod, two client pods `c1` (allowed) and `c2` (not) in another namespace, a `ServersTransport` that verifies the backend.

| Case | Result |
|---|---|
| the objects | the operator made the Middleware `kdb-console-allow` with `ipAllowList.sourceRange` `[10.42.0.8/32]` and attached it to the Ingress as `db-kdb-console-allow@kubernetescrd` |
| a wrong sign-in from the allowed pod, twice | HTTP 401 (it reached `kingresd`; `/api/v1/healthz` answered `{"status":"ok"}`) |
| the same from the other pod, twice | HTTP 403 `Forbidden` from Traefik, `kingresd` never saw it |
| the preset switched to `generic` with `sourceRangesEnforcedExternally` | the Middleware the operator made was removed, the Ingress stayed |

The two clients reach Traefik by its ClusterIP and keep their own addresses, so the peer that the Middleware judged was the client; see the chart README for what happens behind a balancer that translates the source address. The cluster and the images were deleted by name afterwards.

# Landing run (2026-12-02): the merged tree on kind 1.37.0

Tree: `p21-k8s` after the merge of `kingres-18` (0.2.1 and the fixes since) and the commit "one kept session of the operator's account". kind v0.33.0, Kubernetes 1.37.0, one control plane and three workers, the default storage, PostgreSQL 18. Operator binary built by `operator/scripts/build-image.sh --binaries-only` from the tree. Server image: **not** built by `packaging/docker/build-image.sh`: its build stage fails on a clean Docker cache today (`libssl-dev` needs `libssl3t64` .16 and the dated Ubuntu snapshot of the Dockerfile offers .17; the Dockerfile of `kingres-18` and of the tag `kingres-0.2.1-pg18` is the same file and fails the same way, so this is not caused by phase 21). The image of the run is the released 0.2.1 image with `kingresd`, `kingres-watchdog`, `kingres-cli`, the entrypoint and the health check of the tree copied over it, and `KINGRES_PACKAGING=image`: the Go programs are proved, the packaging of the tree is not.

**Defect found (and fixed in the same branch).** After a node-stop failover a scale-up never ended: the operator signed in as `k8s_operator` on every pass of a scale-up (the sign-in of the formation did not use the sessions that the controller keeps), which together with the controller reached the limit of logins per address of `kingresd` (about 10 a minute), answered 429, and the formation then fell back to the administrator's Secret, which the operator had dropped at the end of the formation (`JoinRetrying: reading the administrator's Secret: not found`). Fixed: one kept session per server until a minute before its expiry or a 401, a hold after a 429 for its `Retry-After` (10 s when none, 5 minutes at most), and the administrator's Secret only while forming and only after a 401; otherwise the condition `NoSession` and a new try on the next pass. Unit tests with a fake API that answers 429 and rejects tokens, and mutants (each fails a test): `kingres/operator/internal/controller/session_test.go`, `internal/formation/session_test.go`, `internal/kingres/client_test.go`.

| Test | Result |
|---|---|
| Formation, three servers | Ready in 45 s (three runs) |
| Scale-up 3 to 4, operator killed at +8 s, no administrator Secret (dropped) | Ready in 36 to 44 s (three runs) |
| Scale-up 4 to 5, operator killed at +8 s | Ready in 41 s |
| Node stop of the node of kdb-1 (automatic failover on, 30 s) | the server is `dead` after 33 s; `kingresd` decides the failover by itself; the operator log has no promote, fence or failover call |
| Failover to its end, then the scale-up | **not shown**: in this round the failover task of `kingresd` did not end (it started minutes after the decision, paused once for a decision about possible data loss, and with the node back stopped at "Choose the standby" because the restarted instance waits for its group lease). That is `kingresd`'s failover, not the operator's, and is not worked on here |
| The PinMismatch of the new server seen after the first failover run | **not reproduced**; the first cause was the 429 loop above. A server whose join task fails resets itself and shows a new bootstrap certificate, while `PinFromLog` reads the first log line only; the evidence of that run was not kept, so nothing in the pin rule was changed |

# Run of 2026-12-02 (evening): the tree merged with the main branch of 0.2.2, images built from the tree

Tree: `p21-k8s` at the merge of `kingres-18` `db36071816` (the failover of a vanished server, ADR 0060, and the stuck standby) and the guide fix on top. kind v0.33.0, Kubernetes 1.37.0, one control plane and three workers, the default storage and CNI, operator mode, PostgreSQL 18. Free space on `C:` was 303 GB.

**Images.** All three were built from `git archive` of the tree with the repository scripts (no overlay of an older image this time; the build of the server image now works on a clean cache, the base-image snapshot of 0.2.2): the operator image by `operator/scripts/build-image.sh --binaries-only` and the Dockerfile of the operator, the server image of PostgreSQL 18 by `packaging/docker/build-image.sh --context <tree>`, and the server image of PostgreSQL 19 by the same script on a tree made of `kingres-19` with its `kingres/` folder replaced by the one of this tree (the two branches hold the same `kingres/` folder; the tree of PostgreSQL 19 comes from `kingres-19`). Tags `kingres-p21r:0.3.0-pg18`, `-pg19` and `kingres-p21r:operator-0.3.0`; the server image reports `0.2.1` because the version is the one in `meson.build` of the tree. Ids: pg18 `495610c156ae`, pg19 `780a0fb1598f`, operator `1cc517f0cc97`. About 7 minutes for each server image on this machine (the PostgreSQL 18 build, the one that was timed, took 6 min 40 s with `KINGRES_IMAGE_JOBS=8`).

Offline checks of the merged tree on the host first: `go build` and `go vet` of the control plane (exit 0), the unit tests of `cmd/...`, `internal/cluster`, `failover` (with `journal` and `mapgroup`), `peerclient`, `standby`, `instance`, `httpapi`, `certreload`, `config`, `serverinfo` and `internalapi` (all `ok`, 64 s), the operator module (`go build`, `go vet`, all 8 test packages `ok`) and the chart render tests (`deploy/test/chart`, `ok`, 190 s).

## PostgreSQL 18 on kind 1.37.0

| Test | Result | Time and evidence |
|---|---|---|
| Formation, the operator killed once at +16 s | pass | Ready in 58 s; `initCluster` accepted once, `createRole k8s_operator` 201 once |
| Scale-up 3 to 4, the operator killed at +8 s | pass | Ready in 47 s |
| Scale-down 4 to 3 | pass | 58 s; the claim of the removed server stays (4 claims) |
| Node of kdb-1 stopped (`docker stop`), automatic failover on (30 s) | pass | the server `dead` at +35 s, the failover task running at +35 s (it was minutes in 0.2.1), done at +147 s, outcome `completedWithWarnings`, nothing paused, no decision asked; the operator log has no promote, fence or failover call (0 lines); the groups of kdb-1 are primaries elsewhere |
| The node started again | pass | all three servers live and Ready 63 s after the start, the failover state idle |
| Scale-up 3 to 4 after that failover, the operator killed at +8 s | **fail** | `Blocked`, `PinMismatch`, after 300 s: see the defect below |
| Scale-down 4 to 3 after it | pass | 14 s |
| A server that vanishes (a paused node, connections that hang) | **not shown** | the first attempt chose the node of kdb-1, which held only standbys after the first failover, so no failover was needed; the run was stopped and the second attempt (the node of kdb-2) was started when the machine's WSL service stopped answering (see the worklog); not repeated |

**Defect found on main, not in phase 21: a server cannot be added after a failover.** After the failover above, every `server.add` ended at the step "Register the server in every sharded database" with `registering the node in database kingres_system: SQLSTATE KS001`. The PostgreSQL log of the instance of the map group (`pgdata/log`) names the cause: `ERROR: the catalog of this node (term 0) is older than the sender's (term 1)`, at 18:00:18, 18:20:56 and 18:29:48 UTC (the three attempts: the first one after the failover, a second one on a fresh volume, a third one after the node and its claim were removed again); the catalog of the instance that runs the call kept its old term after the promotion in the failover. It is not transient: the three attempts, 30 minutes apart, ended the same way, while the same scale-up before the failover worked. `kingres.node` showed the new primary of group 1 (`kdb-0:6432`) and the catalog was otherwise right. The message is cut by `cleanPG` in `control-plane/internal/membership/add.go` (`registerNodeOn`), so the task shows only the SQLSTATE. The cause is in the extension `kingres_shard` and the failover (main code), so it is reported and not patched here.

What the operator did with it: the failed task left the new pod half joined (a server certificate and CA of the cluster on its volume, the state `uninitialized`), which `kingresd` itself describes ("add it again to finish"). The next passes read the first `internal API bootstrap certificate` line of the pod's log (the pin of the unchanged rule) and the certificate that the pod now serves, found them different and, after the two minutes of grace, set the condition `Blocked` `PinMismatch` and sent nothing (the rule worked as designed: the cluster was not changed). A pod restarted on that volume writes no such line at all (`Joining()`), so the log gives none. The way out is to lower `servers`, delete the pod and its volume claim, and try again after the fix on main. The landing run of 2026-12-02 (earlier today) saw the same `PinMismatch` and could not name the cause; this is it.

**Update of 2026-12-03.** The defect above (`KS001` on a server add after a failover) was fixed on the main branch (`42bebf666e`: `add_node` no longer sends the catalog term claim to the node it adds) and merged into this branch. The runs of the scale-up after a failover, PostgreSQL 19, the vanished server, Kubernetes 1.35, the budget disruption and finalizer cases and T13 are repeated after it; their results are not in this record yet.

# Reruns after the fix of the server add (2026-12-03): commit `7ec7765096`

Images rebuilt from that commit with the repository scripts (operator `f5017ad6e100`; the server images for PostgreSQL 18 and 19 on the tree of `kingres-19` with this tree's `kingres/` folder). Kubernetes 1.37.0 (one control plane, three workers) with PostgreSQL 18 and 19, and 1.35.8 with PostgreSQL 18; operator mode; each run makes its own cluster and removes it. Free space on `C:` 291 to 294 GB. Times are seconds. The vanished server is a paused node container (its connections hang, nothing is refused); the lost node is a stopped container.

| Test | pg18, 1.37 | pg19, 1.37 | pg18, 1.35 |
|---|---|---|---|
| Formation, operator killed once | pass 60 | pass 55 | pass 68 |
| Scale-up 3 to 4, operator killed at +8 s | pass 40 | pass 43 | pass 42 |
| Scale-down 4 to 3 | pass 33 | pass 23 | pass 36 |
| Lost node, automatic failover: running at / done at | 33 / 137 | 33 / 117 | 33 / 126 |
| Node back: Ready | pass 66 | pass 45 | pass 68 |
| Scale-up after that failover (the case of KS001) | **pass 42** | **pass 42** | **pass 40** |
| Scale-down after it | pass 24 | pass 24 | pass 14 |
| Vanished server (kdb-2): dead at / failover running at / done at | 32 / 116 / 369 | 31 / 42 / 128 | 42 / 32 / 116 |
| Node back after it | pass 53 | pass 100 | see below |
| Scale-up after the vanished-server failover | pass 43 | pass 43 | pass 40 |
| PDB toggle (a server dead: `maxUnavailable` 0, back to 1) | pass, recovered in 133 | pass, 133 | pass, 134 |
| Finalizer (the resource deleted) | pass, 1 s | pass, 1 s | pass, 1 s |

Every failover ended `completedWithWarnings` with nothing paused and no decision asked; the operator log has 0 promote, fence or failover calls; `initCluster` and `createRole` once. On 1.35.8 the check after the vanished server read `Degraded` with the three servers `live` and the failover idle right after the node came back (a check at one instant; the scale-up, PDB and finalizer steps after it passed); it was not looked into further, and it did not occur on 1.37 in either major. In 0.2.1 the failover of a vanished server started 14 minutes late; it now starts after 32 to 116 s (the run on pg18 1.37 took 116 s to start, because the calls to the paused server wait for the connect timeout of the fix).

**T13 and `build-charts.sh`.** `deploy/build-charts.sh --planned` ran the lint of all sets of values, the render tests and kubeconform, packaged both charts and wrote the checksums: exit 0, 224 s. A local `registry:2` on port 59100: both charts pushed with `helm push --plain-http`, pulled back with `helm pull`, the pulled file equal to the pushed one byte for byte (`sha256sum`), and the registry digest the same on push and pull. The registry container and its image were removed. The run against the real Docker Hub stays a manual run before the release.

Cleanup: the three clusters, the images `kingres-p21r:*` and both `kindest/node` images, `~/kw-p21/run` and `~/kw-p21/tmp` were removed by name.

# Reruns on the merged tree (2026-12-04): commit `969c479eee`

Images rebuilt from the merge of `kingres-18` (`6e08759e73`) with the repository scripts; kind v0.33.0, one control plane and three workers, operator mode, the same scenario script as the run of 2026-12-03 with the failure dumps on. Times are seconds.

| Test | pg18, 1.37 | pg19, 1.37 (first) | pg19, 1.37 (second) | pg18, 1.35 |
|---|---|---|---|---|
| Formation, operator killed once | pass 66 | pass 95 | pass 58 | pass 59 |
| Scale-up 3 to 4, operator killed at +8 s | pass 42 | pass 43 | pass 40 | pass 42 |
| Scale-down 4 to 3 | pass 66 | pass 35 | pass 34 | pass 36 |
| Lost node: dead at / running at / done at | 22 / 33 / 129 | 32 / 32 / 126 | 33 / 33 / 129 | 23 / 34 / 131 |
| Node back: Ready | pass 49 | pass 70 | pass 64 | pass 48 |
| Scale-up after that failover | pass 42 | pass 39 | pass 37 | pass 39 |
| Scale-down after it | pass 36 | pass 36 | pass 25 | pass 36 |
| Vanished server: dead at / running at / done at | 33 / 33 / 116 | 360 / 40 / not done (paused) | 33 / 33 / 131 | 34 / 34 / 121 |
| Node back after it | pass 39 | fail (failover still paused) | pass 61 | pass 7 |
| Scale-up after the vanished-server failover | pass 37 | fail (`ScaleHeld`) | pass 40 | pass 42 |
| PDB toggle | pass 120 | fail (`maxUnavailable` stayed 0) | pass 134 | pass 123 |
| Finalizer | pass 0 to 1 | pass | pass | pass |

The first pg19 run paused the vanished-server failover in "Make the catalog follow" (`promote_incomplete ... could not connect to node 6 (kdb-0:6433)`); the PostgreSQL log of kdb-0 shows name resolution failing for 4 minutes during the pause (probably a CoreDNS replica on the paused node). It stayed paused after the node was back; see the work log of 2026-12-04. The second run moved the CoreDNS pods off the victim node first (none was on it) and passed.

Manual upgrade test (`deploy/test/upgrade/run-kind.sh`, Kubernetes 1.37.0): with the old image 0.2.1 and the new image of this tree, 0 failed on PostgreSQL 18 and 19 (the pods 19 to 23 s each). With the old image 0.2.2 every step passed except the alert `versionMismatch`, which stays raised because the new image of this tree reports 0.2.1.

# Third round (2026-12-06): the Kubernetes fixes of 0.3.1 on kind

Images built from the branch of the fixes (commit `b4e0b2a4d0`) with `packaging/docker/build-image.sh` (server, PostgreSQL 18, tag `kingres/kingres-fix:0.3.0-pg18`, `pullPolicy: Never`) and `operator/scripts/build-image.sh --arch amd64` (operator, loaded as `kingres/operator:fix`); kind v0.33.0, Kubernetes 1.37.0, one control plane and three workers, kindnet, local-path storage, helm 3.22.1. The 0.3.0 operator and server images are the ones built from the tag `kingres-0.3.0-pg18` (revision `e6127d9cd4`).

| Test | Result | Evidence |
|---|---|---|
| Formation with `initial.networkRules: [{source: 10.244.0.0/16}]` and a NetworkPolicy for the namespace `apps`, no Secret of the user (operator path) | pass | Ready in 64 s; `kingres-cli network show` lists the two loopback rules and `hostssl all all 10.244.0.0/16 scram-sha-256` with the description, revision 1 |
| The bootstrap Secret kept; the `Formed` message | pass | `kdb-admin-bootstrap` present after the formation (made by the operator); the message is "the cluster is formed; the first administrator's password is in the Secret kdb-admin-bootstrap (made by the operator and kept): sign in, change the password, then delete the Secret" |
| First application connection with no console step | pass | pod of `apps`, `psql 'host=kdb-client.db.svc user=root_admin sslmode=verify-ca sslrootcert=<cluster CA>'`: `ssl` true, TLSv1.3, client address 10.244.3.6 |
| Plain connection; another namespace | refused as expected | `sslmode=disable`: `no pg_hba.conf entry for host "10.244.3.7", user "root_admin", database "postgres", no encryption`; a pod of a namespace not in `clientSelectors`: `timeout expired` |
| REST certificate names (new cluster) | pass | `kdb-client`, `kdb-client.db`, `kdb-client.db.svc` beside the console and headless names |
| Reissue on a cluster made by 0.3.0, then `helm upgrade` of the operator chart to the branch | pass | the names were missing before (serial 3B6DD63E...); within 20 s a new serial with the three names, verified against `kdb-ca`; no pod restarted; the pods served the new certificate after about 100 s |
| CRD of 0.3.0 refuses `initial.networkRules`; the new CRD accepts it (server dry run); a formed cluster refuses a later change | pass | "initial.networkRules is not supported yet ..." before the upgrade; `created (server dry run)` after; `Blocked InvalidSpec: initial is applied once at the formation and cannot change after it` |
| Refusals through the CRD (API server) | pass | 17 rules: `Too many: 17: must have at most 16 items`; text that is not address/length: pattern; `0.0.0.0/0`, `::1/128`, host bits, `::/0`, `10.0.0.0/7`, `::ffff:10.0.0.0/104` pass the API server |
| The same through the operator | pass | each gave `Blocked=True InvalidSpec`, the rule named with the reason (too wide, overlaps `::/8`, host bits with the masked network), phase `Blocked`, no pod and no StatefulSet |
| Refusals through the chart (`helm template`) | pass, except host bits | `0.0.0.0/0` and `::1/128` refused with a message; 17 rules refused by the schema; 16 rules render. Host bits (`10.244.1.5/16`) render: the formation Job got `initCluster: 400 validation_failed` four times and failed (record `Initiating`); `helm upgrade` with `10.244.0.0/16` formed the cluster |
| Chart path (the guide's 4.2): own Secrets, openssl certificate, `helm install`, formation Job | pass | formed in about 120 s with the Job retries of the failed first attempt behind it; the rule in the network access page and the first connection as above |
| Node drain after a graceful switchover (chart cluster) | pass | `server failover kdb-0 --mode graceful` moved the manager leader to `kdb-1`; `kubectl drain kingres-worker3 --ignore-daemonsets --delete-emptydir-data` evicted `kdb-0` in 7 s; Pending with the volume node affinity, budget 0, cluster `degraded` (dead 1, live 2); after `uncordon` Ready in about 100 s and `healthy` |

Observations: a leftover `<name>-formation-record` and `<name>-ca` of an operator cluster made the next chart install in the same namespace stop with `FormationRecordedButPodsEmpty` (as the guide says, section 8; the first chart attempt of this run hit it). On the new chart cluster `network show` through a port-forward to `kdb-1` and `kdb-2` answered 503 "The local PostgreSQL instance is not available" and to `kdb-0` (manager leader) it answered; not investigated.
