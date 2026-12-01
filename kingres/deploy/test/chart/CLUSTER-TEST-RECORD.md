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
