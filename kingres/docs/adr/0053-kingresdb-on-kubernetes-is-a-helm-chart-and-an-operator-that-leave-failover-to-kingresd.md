<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0053: KingresDB on Kubernetes is a Helm chart and an operator that leave failover to kingresd

- Status: Accepted
- Date: 2026-11-30
- Source in architecture.md: "Phase 21: KingresDB on Kubernetes, a Helm chart and an operator", decisions K-a to K-q (as now decided; tasks 1 to 15); decided by the project owner on 2026-11-30
- Design: [design/kubernetes-phase21.md](../design/kubernetes-phase21.md)

## Context

The owner asked on 2026-11-29 for a Helm chart that installs KingresDB on Kubernetes and an operator that installs it "cloud-native", like CloudNativePG.
Such an operator runs one PostgreSQL per pod and is itself the authority for failover. KingresDB already has that authority: `kingresd` holds the
leases, fences, promotes, builds standbys, adds and removes servers and restarts in order ([ADR 0021](0021-failover-in-kingresd.md)), and the project
adds nothing that does a job KingresDB already does. A second authority would fight the first.

The design checked the code and found what shapes the work: a server is the unit of membership, certificates, failover and standby placement, and one
`kingresd` supervises all of that server's instances; the cluster is formed today by a person who reads a one-time token and a certificate pin; the trust
rules of the instances hold IP addresses resolved once, so a rebuilt pod breaks replication unless `kingresd` re-resolves them; the key of the cluster's
certificate authority is one file on one disk. The owner answered the 17 open questions of the design (K-a to K-q) on 2026-11-30.

## Decision

**1. One pod is one server (K-c).** A pod runs one `kingresd` with its own primary and the standbys it hosts for other groups. A pod is sized for the
worst case after a failover, when it hosts more instances than usual; they share one memory limit and one volume. One pod per instance would need a
redesign of standby placement, failover and the sharding catalog and is not done.

**2. `kingresd` stays the authority for failover, fencing, standbys and membership.** The chart and the operator manage Kubernetes objects and ask
`kingresd` through REST for everything else. They never promote, fail over, fence, restore preferred primaries, change a PostgreSQL setting or a managed
network rule, restart an instance or start a rebalance. The operator's REST client is a closed table of operation ids compiled in and compared with
`openapi.yaml` by a test. The operator is not on the path of the data or of a failover: with it stopped the cluster serves and fails over as before. It
never deletes a volume claim and never force-deletes a pod. **Automatic failover is off, as in the product (K-i);** a value of the chart or the
resource can switch it on once at creation.

**3. The operator holds a `kingres_admin` account (K-h).** Adding a server needs the highest cluster role. The operator signs in as its own role
`k8s_operator` with `kingres_admin`, kept in a Secret that only its service account can read, with rotation, and everything it does is in the audit log
under that name. Said plainly: the namespace is the operator's trust boundary, because an operator that can write StatefulSets and read pod logs can
run any pod in its namespace and read every Secret there; a stolen operator password is a full administrator login until it is rotated. A narrower role
that can only add and remove servers is a later increment.

**4. The operator manages the cluster only (K-g).** Servers, storage, versions and updates. Databases, roles, grants and network rules stay with the
console, `kingres-cli` and REST; there is one source of truth for them.

**5. An update is approved by a person with the confirmations, and there is no automatic mode (K-m).** A change of the version in the resource only
stages the update. The `approve` section names the revision and carries the confirmations that the console asks for (a backup exists and is
restorable, the outage accepted for each data group, the typed target version, a visibility gap). The operator passes them to phase 19's run unchanged
and refuses to start when one is missing; it never answers a confirmation on a person's behalf. Nothing restarts by itself.

**6. The escrow of the certificate authority key is switched on at creation (K-n).** The formation calls the escrow operation once and waits until every
recipient holds the copy before the formation record is complete. A sealed copy of the key is then on the disks of the recipients; the cluster survives
the loss of the first server's volume. A value can leave it off, and the status then shows `CaKeyNotEscrowed`.

**7. The cluster is formed by the same code from the chart's Job and the operator (K-o).** The chart's one-time Job runs the formation code from the
operator image, so a chart-only installation needs that image at install time and never runs the operator. The setup token is derived from a formation
key and seeded by an init container; the pin of a joining server is read through two independent channels that must agree; there is no unpinned join.

**8. The custom resource's API group is `db.kingresdb.com` (K-j).** The owner's note is only "the domain is kingresdb.com". The group is the subdomain
`db` of it: the resource is `kingresclusters.db.kingresdb.com`, `apiVersion: db.kingresdb.com/v1alpha1`. A subdomain, not the bare domain, because
Kubernetes convention is a group that is a domain the project controls and a product area under it leaves the bare name free; the same group can carry
the resources of later phases (backup, clone) without a second group; it follows the form of the question's own option (`db.<domain>`). The group
cannot be changed without migrating every resource, so the domain must stay registered for as long as the resource exists.

**9. Publication with signed checksums only (K-l).** The chart files and the operator image archive are listed in the release's signed
`kingres-SHA256SUMS`; the image digests are in the release notes. No registry signature, no cosign, no new key. The charts and the operator image go to
Docker Hub in repositories of their own, by hand, as the server images do.

**10. The operator uses the Kubernetes libraries in a module of its own (K-k).** `controller-runtime` and `client-go` in `kingres/operator`, with its
own `go.mod` and `DEPENDENCIES.md`; nothing of them enters the control plane. The formation code and the REST client use the standard library only.
The module list, versions and licences are recorded in the operator's `DEPENDENCIES.md`.

**11. Reaching the cluster from outside (K-e).** Services (`ClusterIP` by default, `LoadBalancer` or `NodePort` by a value) and an optional **console
Ingress**, off until switched on. The Ingress carries the console only and re-encrypts to the pods; it cannot avoid carrying the REST API under the
console, because they are one origin on one port; it never carries the internal API or the PostgreSQL protocol. Two controllers are tested.

**12. Platforms (K-d, K-f, K-p).** The three newest Kubernetes minor versions at the release, tested on the oldest and the newest of them on kind and
once on k3d; managed services are not tested. The operator image is built for amd64 and arm64, the server image for amd64 only. Left out of the first
version: OpenShift's user numbers, an IPv6-only cluster, more than one cluster per namespace, a REST certificate per pod.

**13. One release, 0.3.0, chart and operator together (K-a, K-b).** There is no stand-alone chart release. Phase 21 ships in 0.3.0 with phases 16, 19
and 20, with the changes of `kingresd` it needs (the peer-address refresh, off outside Kubernetes; the container memory limit; the setting that names
the orchestrator).

**14. Phase 19 must carry out the update for all-container clusters (K-q).** Phase 19's console upgrade is extended to a cluster whose servers all run
from the container image; a mix of packages and containers stays refused. Four requirements on phase 19 (A1 to A4 of the design, section 15.1): the
refusal of container clusters is lifted for all-container clusters; one field reports how a server is installed; an image variant of the per-server
steps publishes which server the run awaits and keeps the same wait conditions; the confirmations of the start request are passed through unchanged.
Phase 19 is built by another team on the branch `p19-upgrade`; that team must accept them and change its answer to its own question Q5. **This is a
dependency of release 0.3.0.**

## Consequences

- **Release 0.3.0 is very large:** phases 16, 19, 20 and 21 together. The changes of `kingresd` (`serverinfo`, `config.go`, the contract) are also
  changed by phases 19 and 20, so the merges take turns. Test time grows by the Kubernetes matrix on both PostgreSQL majors.
- **Nothing of the phase is usable until both the chart and the operator are done**, and a problem in either delays both. The work builds the chart
  first, inside the one piece of work, so that the formation and the security parts are tested early.
- **The update of the operator waits for phase 19.** If phase 19 does not meet A1 to A4 in time, the owner decides what 0.3.0 does; the fallback is an
  operator that does not upgrade and a manual procedure in the guide.
- **A stolen operator password or a compromised operator is a full administrator of the clusters in its namespace.** The design says so in its threat
  list and does not claim more than Kubernetes allows.
- **A second place that sees the CA key** (sealed copies on the recipients' disks) is the price of surviving the loss of the first server's volume.
- **The console Ingress is one more object that behaves differently in every Ingress controller.** Affinity, backend verification and the client address
  seen by the login rate limit are controller-specific; the project tests two controllers and promises nothing for the rest.
- **GitOps users make a second edit for each upgrade** (the approval), and the operator never starts one alone.
- **The API group is public and fixed once users write manifests**; the domain `kingresdb.com` has to stay registered.
- **Needs verification by tests on kind and k3d** (design, sections 3.7 and 21): the DNS and Endpoints behaviour that the peer refresh depends on, the
  stop and start of all pods, the memory limit as the server's memory, the Pod Security level "restricted", the Ingress with each preset, and the
  image variant of phase 19's run with the operator.
- ADR 0021 and ADR 0035 are not changed. The role model, the REST operations and the system database are not changed (additive fields only).

## Alternatives considered

- **The chart first, the operator later (the recommendation of the design, K-a).** An earlier usable result, and a person does the scale-down and
  the upgrade by hand until the operator exists. Not chosen: the owner wants one release with the full story.
- **Everything after 0.3.0 (the recommendation, K-b).** Keeps 0.3.0 as planned and tests the server changes once with the chart. Not chosen: the owner
  wants Kubernetes support with phases 19 and 20.
- **Services only (the recommendation, K-e).** Simpler and predictable; users wire up an Ingress themselves. Not chosen: the owner wants the console
  reachable by an Ingress that the chart creates.
- **One pod per database instance.** Closer to other Kubernetes database operators; a large redesign of standby placement, failover and the sharding
  catalog. Not chosen.
- **The operator as a second failover manager.** It would fight `kingresd` and do a job the product already does. Not chosen.
- **A narrower role for the operator, or `kingres_ops` and a person for each scale-up.** Smaller damage if only the account is stolen, or no standing
  power; the first needs a change of the role model, the second ends automatic scale-up. Not chosen for the first release.
- **Databases and roles as resources.** Fits GitOps; two places can disagree and deleting a resource could delete data. Not chosen.
- **An automatic upgrade mode, or an upgrade started at once by a change of the version.** The operator would answer the backup and outage
  confirmations itself, which the console never lets a machine do. Not chosen.
- **The escrow off with a warning, or a required value.** Nothing extra on disks; a lost disk leaves a cluster that cannot be repaired in place. Not
  chosen.
- **Registry signatures with cosign, for all images or for the new artifacts.** Works with policy tools; adds a key, a tool and a process, and the
  server image would look unsigned. Not chosen.
- **client-go only, or the standard library only, for the operator.** Fewer modules; more code to write and maintain, and more risk of subtle bugs in
  watching and caching. Not chosen.
- **`kingresdb.io`, `kingres.dev` or the bare domain as the group.** The owner named `kingresdb.com`; the bare domain would use up the name for one
  product area.
- **No update on Kubernetes (manual) or a later decision (K-q).** Phase 19 stays smaller; Kubernetes users follow a procedure that is not a tested
  one. Not chosen: the ordering and the safety checks of the upgrade belong in one place, the server.

## Update 2026-11-30: corrections after a focused review of the first record

These notes correct statements of the decision above that the review showed to be wrong or too strong. The owner's answers K-a to K-q are unchanged.

- **The API group (decision 8) is the design's choice, not the owner's.** The owner's answer to K-j gave only the domain `kingresdb.com`. The group `db.kingresdb.com` and the short name `kdb` are the design's recommendation under that domain and wait for the owner's confirmation (question R-P21-2 of the second revision); they cannot be changed after the first release without migrating every resource, so the confirmation is asked while nothing is released.
- **The Ingress consequence (decision 11) was misdescribed.** Behind any Ingress controller every browser has the controller's address, because `kingresd` takes the client address from the connection only. The address limit of the sign-in counts every attempt, successful or not, and is ten a minute per address, so about ten requests a minute from anyone who can reach the Ingress lock every administrator out of signing in (existing sessions continue), and the audit log and the self-lock-out check see only the controller's address. This is not specific to a controller. Until the owner decides whether `kingresd` gets a trusted-proxy setting (R-P21-1), the chart and the operator create no Ingress unless source ranges are set, and none before the formation is complete.
- **The escrow (decision 6) does not make the formation wait and does not by itself let the cluster survive the loss of the first server's volume.** The escrow is `complete` only when a server holds a ready standby of the map group, which a cluster of one server, a cluster without standbys, or a cluster whose standby is still being built does not have; the formation record is therefore complete without it and the status says `CaKeyEscrowPending` or `CaKeyNotEscrowed`. The sealed copy is opened only when the map group is failed over, which a person does (or `kingresd`, if automatic failover was switched on); the operator never does.
- **The image variant of phase 19's run (decision 14, K-q) is offered only when every server reports `packaging: image` and `orchestrator: kubernetes` and the operator starts it.** A compose cluster, a chart-only cluster or a cluster whose operator is stopped keeps the refusal, because the variant waits for a restart that only an operator performs. The variant keeps the signed manifest checks, requires an image digest in the approval, and the operator patches the template only after the run's first `awaitingServer` and deletes a pod only under the guards of the design.
- **Restarts that are not a version change are not driven by the operator in 0.3.0** (a memory limit, an environment value, a certificate): they are staged and a person restarts the pods by the guide's manual procedure, because phase 19's run exists only for a version change.
- **The changes of this phase are named K21-C1 to K21-C9**, because phase 19's design has changes with the same names C1 to C9.

## Update 2026-11-30: the owner's answers to the second round of questions

The owner answered the four questions of the second revision of the design. They change the notes above as follows; the decisions of the record are otherwise unchanged.

- **The API group is confirmed, and there is no short name (R-P21-2).** `db.kingresdb.com` stays (decision 8). The owner chose "no short name", which was not the recommendation: the resource has none, commands use the full name `kingresclusters.db.kingresdb.com`, and the earlier note's "design's choice awaiting confirmation" is closed.
- **The Ingress (decision 11) is protected by both measures (R-P21-1).** The Ingress is created only with source ranges and only after the formation, and `kingresd` gets a setting that trusts a forwarded client address only from named proxy networks, off unless the deployment is Kubernetes and the proxies are named (K21-C10). The cost is a new security-relevant setting with its tests in 0.3.0; a wrong list of proxies lets a sender in a listed network choose its own address, and the chart refuses the list without the network policy.
- **Two controllers are tested (R-P21-3):** ingress-nginx on kind and Traefik on k3d, one preset each; nothing is promised for another controller.
- **If phase 19 has not accepted the container requirements (decision 14) when 0.3.0 ships, the operator ships without upgrades (R-P21-4):** it reports `UpgradeUnsupported`, the manual procedure of the guide is the only one, and the upgrade arrives in the next release. The release is not held, and the chart and the operator are still released together.
- **The console upgrade ships in 0.3.0 with the backup confirmed by the administrator (R-INT-2),** which is the confirmation the operator passes through and never gives (decision 5).
- **The name of the changes** of this phase is now K21-C1 to K21-C10.

## Update 2026-11-30: three points accepted while the operator was built

- `root_admin` is the first administrator the operator makes (the default of `admin-username`); the operator's own account is the separate `k8s_operator`, whose password is rotated by `spec.auth.rotateOperatorPassword` and never touches `root_admin`.
- `initial.networkRules` leaves the resource `Blocked` with reason `InvalidSpec` and nothing is formed, until the read of the current revision of the network access page is on the closed table of operations (K1). The operator never guesses a revision.
- `CaKeyEscrowPending` is a reason of the condition `CaKeyNotEscrowed` (one condition type), not a second condition.

The design says the same in section 24, "Decisions accepted for the operator's first increment".
