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
