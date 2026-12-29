<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# KingresDB on Kubernetes

> **Step-by-step instructions (install, first sign-in, connecting applications, scaling, manual upgrade, removal, troubleshooting, every value and field) are in [kubernetes-howto.md](kubernetes-howto.md).** This page is the reference: the model, the limits and what was tested. **The operator image `kingres/operator:0.6.0` (which both charts use, the Job of the chart and the operator Deployment) is on Docker Hub and on GitHub Packages (`ghcr.io/kingresdb/operator:0.6.0`) with every release from 0.3.1** (0.3.0's image was published afterwards, by hand). It can also be built from the source tree of the tag (`bash kingres/operator/scripts/build-image.sh`).

> **Released in 0.3.0 (2026-12-05), corrected in 0.3.1 (2026-12-07); from 0.4.0 (2026-12-12) the operator upgrades a cluster by an image run (see "Upgrade by the operator" below). There is no console or operator upgrade in 0.3.0 or 0.3.1, and the step from them into 0.4.0 is the manual procedure (see "Upgrade" below).** This page describes the Helm chart `kingres-cluster` and the operator of phase 21 as they are in the source of the tags `kingres-0.4.0-pg18` and `kingres-0.4.0-pg19`. Both have run on clusters (kind 1.35 and 1.37, k3d) with images built from the branch: the formation, scale-up and scale-down, the finalizer, the operator and its Job killed, a stopped node, Pod Security "restricted", the network policy, ingress-nginx and Traefik. The operator upgrade (the image run) and the manual step from 0.3.1 into 0.4.0 ran on kind on PostgreSQL 18 and 19 on 2026-12-10, and so did the certificate that names the client Service with `verify-full`. **Not proved:** the image check pod on PostgreSQL 19, and storage classes other than the local provisioner. Earlier runs on PostgreSQL 19 used the released 0.2.0 image with the branch `kingresd` copied over it. The server images are the release images (`kingres/kingres:0.4.0-pg18` and `kingres/kingres:0.4.0-pg19`); the charts are in the source tree of the tags and, from 0.3.1, also OCI artifacts on GitHub Packages (see below); there is no chart repository. The evidence is in `kingres/deploy/test/chart/CLUSTER-TEST-RECORD.md`; the design is [design/kubernetes-phase21.md](../design/kubernetes-phase21.md); the files are in `kingres/deploy/helm/kingres-cluster/` and `kingres/operator/`.

## The model

One pod is one KingresDB server. Inside the pod, `kingresd` runs the server's primary and the standbys of other groups, as it does on a machine. Kubernetes starts, stops and schedules pods; `kingresd` stays the only authority over the cluster: leases, fencing, failover, standbys, adding and removing servers, the settings of PostgreSQL. The chart and the operator make Kubernetes objects and ask `kingresd` through REST for everything else. They never promote a standby, never restart an instance, and never delete a pod or a volume claim on their own (the operator deletes a pod only after a drain, for a scale-down, and only when an update run names it).

The server id is the stable DNS name of the pod, `<release>-<n>.kingres-hl.<namespace>.svc`, at most 63 characters, so **a cluster is named once and cannot be renamed**, and **a namespace holds one cluster**. Use a short release name and a namespace of its own.

## What you need

- Kubernetes 1.35 or newer (the three newest minor versions at the release: 1.35 to 1.37; the chart's `kubeVersion` is `>=1.35.0-0`), amd64 nodes (the server image is amd64 only), a storage class with `ReadWriteOnce` volumes that honour `fsGroup`, and a network plugin that enforces NetworkPolicy (otherwise the policy is a no-op and the setup token and TLS are the only guards).
- A choice of the PostgreSQL major, 18 or 19. It is never defaulted and cannot change.
- A TLS certificate for the REST port (the chart never serves plain HTTP), from cert-manager or from a Secret of yours.
- Memory: the container limit, 8 GiB or more for production (at least 1 GiB x (1 + standbys per group)). Size a pod for the worst case after a failover, when it holds more primaries than usual.
- Storage: one volume per server, at least `(1 + standbys) x data per group x 1.3`.

## Install with the chart

Make the Secrets first, so that Helm never sees a value:

```sh
kubectl create namespace db
kubectl -n db create secret generic prod-admin-bootstrap --from-literal=admin-username=root_admin --from-literal=admin-password="$(openssl rand -base64 24)"
kubectl -n db create secret generic prod-operator --from-literal=password="$(openssl rand -base64 24)"
kubectl -n db create secret generic prod-formation --from-literal=key="$(openssl rand -base64 48)"
```

Then a values file:

```yaml
postgresMajor: 18
servers: 3
resources: {memory: 8Gi}
storage: {size: 200Gi}
auth: {existingSecret: prod}
tls: {existingSecret: prod-rest-tls}   # kubernetes.io/tls with ca.crt, or use tls.certManager
scheduling: {antiAffinity: required}
```

```sh
helm install kdb kingres/deploy/helm/kingres-cluster -n db -f values.yaml
```

(In 0.3.0 the chart was installed from the source tree, as above; it was not published. From 0.3.1 the two charts are also published as OCI artifacts on GitHub Packages, `oci://ghcr.io/kingresdb/charts/kingres-cluster` and `oci://ghcr.io/kingresdb/charts/kingres-operator`, and the images are there too as an alternative to Docker Hub: `ghcr.io/kingresdb/kingres:<version>-pgNN` and `ghcr.io/kingresdb/operator:<version>`, with the same digests. Set `image.repository` and `formation.image.repository` of the chart (and the image of the operator chart) to them where Docker Hub is limited or blocked.) The chart refuses to render, and says what to set, when a required value is missing, the memory or the major is wrong, the name is too long, or the Ingress lacks what it needs; the list is in the chart's [README](../../deploy/helm/kingres-cluster/README.md).

The pods start empty. The formation Job then initialises server 0 and joins the others; it runs the command `kingres-operator form` of the operator image (`kingres/operator:<version>` on Docker Hub, or built by `operator/scripts/build-image.sh`; the chart value `formation.image` names it), which must be pullable or loaded into the nodes before the install, or the pods stay uninitialized. When the Job has finished, sign in to the console as the user of `prod-admin-bootstrap`, change the password, delete that Secret, and reach the console with

```sh
kubectl -n db port-forward svc/kdb-console 8091:8091     # https://localhost:8091, the certificate has the name localhost
```

`kingres-cli` uses the same address with `KINGRES_URL=https://localhost:8091` and `KINGRES_CA_FILE` set to the CA. PostgreSQL clients use the Service `kdb-client`, port 5432; allow them in `networkPolicy.clientSelectors`. **Two gates must both admit them:** the NetworkPolicy (`networkPolicy.clientSelectors`, the pods that may reach the port) and the network access rules of the cluster (the default rules admit loopback only; from 0.3.1 `initial.networkRules` adds a TLS password rule for a network when the cluster is made). **From 0.4.0** the PostgreSQL server certificate names the client Service too (`kdb-client`, `kdb-client.<namespace>`, `kdb-client.<namespace>.svc` and `kdb-client.<namespace>.svc.cluster.local`), so an application can connect with `sslmode=verify-full` and the CA of the cluster (`ca.crt` of the Secret `<name>-ca-bundle`, or `pki/ca.crt` of a pod); `verify-ca` still works. A server gets the new names when its certificate is next issued (a renewal, a new server); until then it presents the pod names only, and `verify-full` against the Service fails for connections that reach it. To have them now, renew the certificate of each server (the operation `renewServerCertificates`, `POST /servers/{serverId}/certificates/renewals`), after the pods run the 0.4.0 image and its template (the setting `KINGRES_CERTIFICATE_DNS_NAMES` comes with the 0.4.0 image and the operator or chart of 0.4.0, so the pods restart once in the upgrade into 0.4.0).

## Memory

The chart derives the quota of every server from the container limit: `floor(limit x 0.5 / (1 + standbys))`, at least 512 MiB. Since 0.3.0 `kingresd` reads the memory limit of the container (its cgroup) as the memory of the server (`/this-server/resources` `totalBytes`; checked on kind: a 2Gi limit on a node of 31 GB gives 2147483648). The chart sends the quota when a server forms or joins; neither the chart nor the operator changes it later, and a change of the limit restarts nothing by itself (check the quota after the restart). The use of the memory profiles of phase 20 inside a pod has not been tested.

## What the chart alone does not do

These are procedures for you; the operator will do them.

- **Scale down.** Drain and remove the server first (`kingres-cli server drain <id> --remove-when-done --wait --yes`), then lower `servers` by exactly one with `helm upgrade`. A StatefulSet otherwise removes its highest pod without a drain. The claim stays; delete it yourself when you are sure.
- **Upgrade: there is no console or operator upgrade on Kubernetes in 0.3.0 or 0.3.1, and the step into 0.4.0 is manual. Use the manual procedure below; from 0.4.0 on see "Upgrade by the operator".** (Decided on 2026-12-03, the fallback R-P21-4 of the design: the update run of phase 19 for pods and the operator's update controller came later, together, in 0.4.0. The operator of 0.3.x reports `UpgradeUnsupported` and changes nothing; the console's upgrade does not offer a cluster of pods.) A new chart version changes the template and restarts nothing (the update strategy is `OnDelete`). The procedure, for a chart or an operator cluster, one KingresDB version to the next of the same PostgreSQL major, after a backup and after pulling the new image on the nodes that host servers:
  1. Change the image of the StatefulSet (`kubectl set image sts/<name> kingresd=<new image>`, or `helm upgrade` with the new chart for a chart cluster; for an operator cluster change the image of the StatefulSet by hand and, afterwards, `spec.version` and `spec.image` to match). Nothing restarts.
  2. Delete the pods **one at a time, the server of the manager leader last** (the Servers page, or `isManagerLeader` in `GET /api/v1/servers`). After each one wait until the pod is Ready on the new image, every server is live, and every standby streams with a small lag; do not delete the next pod before.
  3. When every pod runs the new image, update the extensions as in [upgrade.md](upgrade.md): `ALTER EXTENSION ... UPDATE` in every database, on every primary instance of every server.
  4. Check that the alert `versionMismatch` is gone and every server is live.
  While the pods differ the cluster is mixed: see the mixed-version rules of [upgrade.md](upgrade.md) (distributed scans fail until the extensions are updated; no server is added or removed; no switchover). There is no rollback; the backup is the way back. The test `kingres/deploy/test/upgrade/test-upgrade.sh` runs exactly these steps on a cluster of pods (on kind with `run-kind.sh`).
- **A change of the memory limit** is restarted the same way.
- **A lost node.** A pod on an unreachable node stays `Terminating`; the chart never force-deletes it. Once you know the node is gone, taint it `node.kubernetes.io/out-of-service` (Kubernetes 1.28 and newer), or delete the node object. Failover is `kingresd`'s: it is off by default, so fail the groups over by hand or switch it on in the console.
- **Backup.** Release 0.4.0 has a managed backup and restore ([operator-guide.md](operator-guide.md), section 7a), off until switched on; it was not run on Kubernetes. A restore of a cluster works in containers (run on plain Docker servers with a restart policy, which it needs: every `kingresd` exits once during the restore); it has not been run on Kubernetes. A snapshot of the volumes is not a backup of a cluster of several groups. A namespace is not a backup either: deleting it deletes the claims.

`helm uninstall` leaves the volume claims and the Secrets. Installing again with the same name in the same namespace adopts the cluster.

## Upgrade by the operator

**Available from 0.4.0 (decided by the owner on 2026-12-06). The step into 0.4.0 is the manual procedure above:** the run is a task of the *running* `kingresd`, and a cluster that runs 0.3.0 has none. From 0.4.0 on the operator can do the upgrade to a release that has no new migration of the system database; this section is for that. **0.5.6 to 0.6.0 is the manual procedure above** (0.6.0 has new migrations: see "From 0.5.6 to 0.6.0" in [upgrade.md](upgrade.md)).

The design is [design/kubernetes-upgrade-image-run.md](../design/kubernetes-upgrade-image-run.md). `kingresd` stays the authority: it chooses the order of the servers (the manager leader's server last), runs the preflight (the checks P1 to P14 of [upgrade.md](upgrade.md)), waits for every standby to be in sync before the next server, migrates the system database and updates the extensions. The operator only starts the run after you approved it, and deletes the one pod that the run says it waits for. It never pauses, resumes or cancels the run, never rolls back, and never answers a confirmation for you.

**What you need.** Every server runs from the image (`orchestrator: kubernetes`) and runs a version that has the image run; the project release key is trusted by the cluster (the image carries the key files, and `kingresd` reads them: add the published key string once with `kingres-cli upgrade key add --key-string KEY`, no endorsement; it shows as pending and becomes trusted at the next `upgrade key list` or the next pass of the upgrade job once every server lists it; [ADR 0080](../adr/0080-a-server-that-runs-from-an-image-reads-the-release-keys-of-its-image-for-the-key-state-of-the-cluster.md)); the pod spec is part of the trust root (a volume mounted over `/opt/kingres/share/release-keys` could pass the check, and whoever writes the pod spec can also change the image; the charts and the operator mount nothing there), and a retirement of a key arrives with the next image; the signed files of the target release (its manifest, not the packages) are in the store of the cluster (fetch them in the console, which needs the setting `fetchEnabled` that only an administrator switches on, or upload them); the operator asks `kingresd` to fetch the release only when `fetchEnabled` is already on, and never changes that setting; a backup that you have restored at least once; every pod Ready; the same PostgreSQL major (the tag cannot change it); a target that is newer, from a version the release upgrades from (`min_from` of its signed manifest, the check P4), and a release that does not change the internal API or the preload list (otherwise the preflight says to use the manual procedure with every pod stopped).

**Steps.**

1. Change `spec.version` and `spec.image.digest` (the `sha256:` digest of the image you pulled and checked; a tag alone is refused). Nothing restarts: `status.update` says `Staged` with a revision number, and the condition `UpdatePending` says what to do.
2. Approve that revision in `spec.update.approve`:

   ```yaml
   spec:
     update:
       approve:
         revision: 1                      # the number in status.update.revision
         imageDigest: sha256:...          # the same digest as spec.image.digest
         typedVersion: 0.6.0              # the target version, typed again
         backupConfirmed: true            # a backup exists and is restorable (nothing checks it)
         acceptedOutages: ["2"]           # the groups without a synchronous standby (the condition UpdateBlocked lists them)
         acceptVisibilityGap: true        # only when a database uses atomic visibility
   ```

   An approval of another revision is no approval: each staged revision is approved on its own, and an approval of an old one never matches a new one. The operator starts nothing while a confirmation is missing and says which one in the condition `UpdateBlocked`. `kingresd`'s own preflight can still refuse (a failover under way, a server stopped on purpose, a critical alert): the condition lists its checks.

   **With the default of 3 servers and 1 standby per group, no group has a synchronous standby**, so **every approval needs `acceptedOutages`** listing the groups. The condition `UpdateBlocked` (reason `PreflightBlocked`) names the groups that need it; copy them into the approval. An approval without them is refused by the preflight and nothing starts.

   **On kind**, a node must know the image under its digest name: the pods are started from `repository@sha256:...`, so an image loaded by tag alone (`kind load docker-image`) is not known to the node under that name. Load the image so that the node holds it under the digest (check with `crictl images --digests` in the node container), or pull it from a registry the node can reach.
3. The operator starts the run (`kingres-cli upgrade status` and the Upgrade page show it as an image run and name the server it waits for). The Upgrade page and `kingres-cli upgrade start` never start the run of a cluster of images: they refuse and say to change the resource. Only after the run has set the cluster `mixed` (the routing settings are off) does the template of the StatefulSet take the new image; then, one server at a time, the pod that the run waits for is deleted (a normal delete, never forced) and the run waits for it to come back on the new image and for its standbys to be in sync before it goes on.
4. At the end the run migrates the system database, updates the extensions in every database, switches the routing settings back and clears `mixed`; the operator clears `status.update` and the conditions, and lets a held scale-up or re-add go on. While the update runs the operator holds every other change that touches pods (a scale, a memory change, a certificate rotation) and keeps the disruption budget at 0; a change of `spec.version` meanwhile waits until the update ends and the template keeps the approved version and digest.

**The image check on the nodes (`spec.update.imageCheck`).** With the default `Manual` the operator makes no check: pull the image on the nodes that host servers yourself (`kubectl run`, the check of the guide) so that no pod ends in `ImagePullBackOff` after the first server was restarted. With `Pod` the operator does it before the start: for every node that hosts a server it makes one short-lived pod pinned to that node, with the approved digest and the command `kingresd -version`, waits for it (at most 10 minutes) and deletes it. The check passes when every pod ended well and ran the approved digest. A node that cannot pull or run the image gives the condition `UpdateBlocked` with the reason `ImageCheckFailed` and the node and the registry's own message; **nothing is started**, and the check is made again after two minutes, so fixing the registry or the pull secret is enough. A pass counts for the staged revision and the digest for an hour. It needs the verb `create` on pods, which the operator chart gives only with `imageCheck.enabled=true` (and then it also renders an admission policy that lets the operator create nothing but that pod; see the chart README); without it the reason is `ImageCheckPolicyMissing` (the operator may not read the admission policy; the message says to set `imageCheck.enabled=true`), and a policy in force while the Role lacks the verb is `ImageCheckNotAllowed`; if the admission policy refuses the pod (an image from a repository that the chart does not list, or a pull secret it does not list) the reason is `ImageCheckRefusedByPolicy` and the message names the rule: list your repositories and pull secrets in `imageCheck.imageRepositories` and `imageCheck.pullSecrets` of the operator chart; a missing policy binding is `ImageCheckPolicyMissing`. The check pod names the pull secrets itself (those of `spec.image.pullSecrets`, else those of the default service account of the namespace), and the operator chart's policy allows only the names in `imageCheck.pullSecrets`: list them, or the check is refused with `ImageCheckRefusedByPolicy`. A cluster with a `globalDefault` PriorityClass needs `imageCheck.allowedPriorityClasses` and `imageCheck.maxPriority` in the chart too. A LimitRange that adds defaults, or a mutating webhook that adds labels, environment, volumes or containers to every pod, makes the check fail closed (the message names the rule): exclude the pods with the label `app.kubernetes.io/component: image-check` from the webhook. It does not cover a pod that Kubernetes later moves to another node: the run's 30 minute wait for the image is the net for that.

**Who approved.** `kingresd`'s audit event `upgrade.start` carries the digest and the name of the *field manager* that last wrote `spec.update.approve` with the time (for example `kubectl-edit`). A Kubernetes object does not record the user of a write: the record of the user is the audit log of the Kubernetes API server, which you must keep if you need it.

**When it stops.** If the new image cannot be pulled or the new pod does not start, the run waits 30 minutes for that server and then pauses; the condition `UpdateBlocked` says `RunPaused` with the reason, and the cluster stays `mixed`. Fix the cause (pull the image on the node by hand: the guide's `kubectl run` check before the upgrade avoids it) and resume the run in the console; the operator goes on. A run that fails or is cancelled in the console leaves the cluster `mixed` and the pods as they are: finish it with a new run to the same target, or follow the stop-state table of [upgrade.md](upgrade.md). There is no rollback: the way back is the backup. To stop everything, pause or cancel in the console; the operator never does.

**Refusals.** A downgrade (the resource is `Blocked` with `UnsupportedVersion`, and `kingresd` refuses it too); a target below `min_from`, a changed internal API or preload list, a target with a migration of the system database that the running release does not have (P4, P10, P14: use the manual procedure); a cluster that mixes servers from packages and from images (P3 names them); a version that has no image run (`UpgradeUnsupported`, `NoImageRun`); a release that is not in the store (`ReleaseNotInStore`).

**What was run.** The flow is tested with fakes of `kingresd` and of Kubernetes (unit tests of the operator, of the run, of the preflight and of the image check) and on kind: the kind test `deploy/test/upgrade/test-operator-upgrade.sh` (the refusals, the approval, a pod deleted once and only once with the operator killed after each deletion, a pod deleted by hand, on PostgreSQL 19 only) ran on kind (kind v0.33.0, node image Kubernetes v1.37.0) on PostgreSQL 18 and 19 on 2026-12-10 and passed, and so did the manual step from 0.3.1 into 0.4.0; the image check pod and its reasons were run on kind on PostgreSQL 18 only. The operator's Role gains the verb `delete` on `pods` (a Role cannot name a pod by a pattern).

**If the upgrade fails, roll forward.** There is no operator rollback, and a restore of the cluster is not offered as the exit of a failed image upgrade (it has not been run on Kubernetes, and a restore is refused beside an unfinished image run). Fix the image or the cause and approve the upgrade again for the same target.

## Change data capture on Kubernetes

**From 0.6.0** a cluster of pods can run the Debezium mirrors of [change-data-capture.md](change-data-capture.md) (MySQL, MariaDB, SQL Server, Oracle and Db2). The design is `kingres/docs/design/cdc-kubernetes.md` and ADR 0086. It is off by default: a chart or resource without `cdc.enabled` renders the same pod as 0.5.x, byte for byte. Mirrors of a PostgreSQL source with the native engine need no sidecar and work without it.

**What it adds to every server pod.** A second container, `cdc-runner`, from its own image `kingres/cdc-runner:<version>` (a Java runtime and the Debezium engine; the server image has none). It runs as user 10002 and group 10002 (`kingresd` stays 10001), with a read-only root file system, no capabilities, no service account token and no access to the data volume. It shares only emptyDir volumes: `cdc-run` (memory-backed, 1 Mi: the socket `runner.sock` and the report `report.json`), `cdc-state` (the offset and history files of the runner, `cdc.runner.stateSize`, default 512 Mi) and, only when `cdc.drivers` is set, `cdc-drivers`. The pod `fsGroup` 10001 gives the socket group 10001 and mode 0660, so `kingresd` reaches it and no other user does. `kingresd` finds the socket through `KINGRES_CDC_SOCKET`, which the chart sets only when `cdc.enabled` is true. The sidecar writes `report.json` every 30 seconds (version, protocol, Java runtime, the drivers with their digests, `maxRunners`, free memory); `GET /cdc/servers` shows it per server, and a mirror is accepted only when every server reports a ready runner.

**Values (chart; the same fields are `spec.cdc` and `spec.secrets` of the resource):**

```yaml
cdc:
  enabled: true
  runner:
    image: kingres/cdc-runner
    tag: ""             # default: the version of the cluster
    digest: sha256:...  # required with cdc.enabled: a tag alone is refused
    heapMB: 512         # one runner JVM
    maxRunners: 2       # runners at one time, per server
    stateSize: 512Mi
    resources: {memory: "", cpu: ""}   # empty: derived
  drivers: []           # see below
  egress: {restrict: false, allow: []}
secrets:
  keySecret: ""         # the Secret that holds the key of the credential store
```

The memory of the sidecar (request and limit) is `maxRunners * (heapMB + 512) + 128` MiB, 2176 Mi with the defaults; chart and operator refuse a lower value. The CPU request is 500m with no limit. Plan every node for the server container plus the sidecar. The chart and the operator hand `cdc.runner.heapMB` to `kingresd` as `KINGRES_CDC_HEAP_MB`, so the server and the sidecar always use one value; the product setting `cdc.runnerHeapMB` is the host (package) setting and is not used in a pod. The 512 MiB per runner that the formula adds to the heap is the allowance for everything else: the runner is started with `-XX:MaxMetaspaceSize=192m`, `-XX:MaxDirectMemorySize=128m` and `-XX:ReservedCodeCacheSize=64m` (the same options apply to a runner of a host package). Thread stacks, the garbage collector and native memory are not bounded; the rest of the 512 MiB is their margin. A runner that reaches one of the three bounds ends alone with an OutOfMemoryError instead of reaching the limit of the container. If you set a smaller limit than the formula gives, or raise `heapMB` beyond what the limit allows, that protection is gone. The state cache `cdc-state` is an `emptyDir` with a size limit (`stateSize`, 512 Mi by default): a cache that grows beyond it **evicts the whole pod**, server included, so size it for the largest schema history you expect.

**Drivers.** The image carries no Oracle, Db2 or MySQL driver (their licences). Two ways, which must not be mixed in one cluster (the volume `cdc-drivers` of the second hides the drivers directory of the first):

1. **A derived image.** `FROM kingres/cdc-runner:<version>`, then `USER root`, a build step `kingres-cdc-driver add --kind <kind> --sha256 <hash> <file>` (the script refuses to run unless it is root), and `USER 10002:10002` again at the end (the image must not run as root); set `cdc.runner.image` to it and `cdc.runner.digest` to its digest. The SHA-256 is required.
2. **A download by an init container.** `cdc.drivers: [{kind, url, sha256, authSecret}]` makes the init container `fetch-cdc-drivers` (the runner image, user 10002) download each https URL into the volume and check the SHA-256 before the driver is added to the manifest. A wrong hash, a redirect to a URL that is not https, a URL with a login, or a file name that does not end in `.jar` fails the init container and so the pod: it never starts with a driver it did not verify. At most 6 entries. A private mirror needs a login: put `username` and `password` into a Secret and name it `authSecret`; it is mounted read-only into the init container only, never into the sidecar or `kingresd`. The drivers of one kind use the same `authSecret`. Each server downloads on its own; the condition `CdcDriversDiffer` says when two servers hold different digests (for example a mirror that serves a new file to a late pod).

**The key of the credential store.** A mirror keeps the password of its source in the credential store of the cluster (ADR 0064 to 0067). `secrets.keySecret` names a Secret with the key `key`; it is mounted read-only, mode 0400, into `kingresd` only, and `KINGRES_SECRETS_KEY_FILE` points to it. The sidecar never sees it.

**The network.** The sidecar shares the network namespace of the pod. Two consequences. First, the runner reaches the source from the address of the pod, which changes when the pod moves: allow the source from the pod network, not from one address (a source test shows the note `egress_address_not_stable`). Second, the address filter that the kernel applies to a runner on a host install does not exist in a pod: a runner can reach what the pod can reach, including `127.0.0.1` of the pod. The pod network is the confinement. `cdc.egress.restrict: true` adds an egress part to the NetworkPolicy (it needs `networkPolicy.enabled` (chart and operator refuse `restrict: true` without it) and a CNI that enforces egress): the servers of the cluster (8091, 8092, 5432 and the instance ports), DNS in `kube-system`, and what `cdc.egress.allow` lists (a `cidr` no wider than /8 for IPv4 or /32 for IPv6, 1 to 16 ports each). A source that is not listed is then unreachable; that is the intent. The chart appends its `networkPolicy.egress` to it; the resource has no such field, so an operator cluster adds rules through `cdc.egress.allow` only.

**Switching it on and off.** A change of `cdc.enabled` changes the pod template, so it is staged: the operator sets `restartRequired` and restarts nothing; a rolling restart that you start (one pod at a time, the manager leader last) brings it in. The product switch of the same name (`cdc.enabled` in the settings of the cluster, off by default) is separate. **Switching the sidecar off while mirrors are active is refused** by the operator: it keeps the sidecar in the template exactly as the live template has it (image, digest, drivers, sizes, whatever the resource says in its `cdc` block meanwhile), sets the condition `CdcDisableRefused` and says why in an event; stop or finish the mirrors first. With the chart alone there is no such check: stop the mirrors before `helm upgrade`.

**Status (operator).** `status.cdc` lists per server `Ready`, `Absent` (no socket or no report), `Incompatible` (the version of the sidecar is not the server's) or `Unreachable`, with its drivers, and the count of active and paused mirrors. Conditions: `CdcRunnerReady` (`False` when a sidecar is missing or unreachable, or its runners keep failing: reason `RunnersFailing`), `CdcDriversDiffer`, `CdcImageMismatch` (expected while an image run is in progress), `CdcSidecarMissing` (mirrors are active and the resource has no sidecar) and `CdcDisableRefused`. The operator reads this with two read-only operations of the role `kingres_ops` (`listCdcServers`, `listCdcMirrors`); it creates no mirror and holds no source credential.

**A failing runner does not take a server out of service (with one exception: memory).** The launcher is the main process of the sidecar. When a runner (the JVM) fails or cannot start, the launcher counts the failed run and reports it in `report.json` (`runnerFailures`, `lastRunnerExit`), and it goes on: it refuses no connection, because it cannot tell which mirror a connection belongs to, and one broken mirror must not hold back the others. The pace of a broken mirror is set by `kingresd` for that mirror alone (a wait of 1 s growing to 30 s, and the pause `runner_failing` after `cdc.runnerMaxRestarts` failures in an hour). A run counts as failed when the runner ends with an error within 60 seconds; a clean end of another runner (a source test) does not clear the count, a runner that lived 60 seconds does. Three failed runs in a row, the last within 10 minutes, make the server's report say `runnerFailing`: `kingres-cli cdc servers` shows it and the operator sets `CdcRunnerReady` to `False` with the reason `RunnersFailing` and the last exit. The sidecar has no probe that the pod waits on.

**What an out-of-memory kill does.** The JVM is bounded as described above, so a runner that is too big normally ends alone with an OutOfMemoryError. If the container limit is nevertheless reached, the kernel kills **the whole container**, not one runner: on a default kubelet the cgroup is created with `memory.oom.group` set, so the launcher and every runner of the pod die together (exit code 137, `OOMKilled`). The container is restarted at once; the pod stays Ready if it restarts quickly, and the mirrors of that server resume from their saved position through the supervisor. One such kill is harmless. A container that is killed again and again goes into CrashLoopBackOff, and while it waits the pod is not Ready and leaves the Services: this is the one way a fault of the sidecar can reach the server, so size the limit with the formula above, leave the margin, and watch `kubectl get pod` for restarts of `cdc-runner`. The state cache is the other way: it is an `emptyDir` with a size limit, and exceeding it evicts the whole pod.

**Upgrades.** The sidecar and the server of a pod must be one version. With `cdc.enabled` the approval of a pending update needs `update.approve.runnerImageDigest` next to `imageDigest` (without it the update is blocked with the reason `RunnerDigestMissing`; an old approval of a finished update is left alone), and the operator puts both images into the template at the same moment. Install the new CRD before the new operator (the fields are new). The optional image check pod (`update.imageCheck: Pod`) checks the server image only, not the runner image: pull the runner image on the nodes beforehand. There is no rollback; the backup is the way back.

## The CA key

The first server holds the key of the certificate authority of the cluster. With the escrow on (the default; `initial.caKeyEscrow`), a sealed copy goes to the servers that can become the manager leader, but only once a standby of the map group is ready; until then the status of the operator says so. With the escrow off, copy `pki/ca.key` and `pki/revoked.json` off the cluster. Without the key a cluster cannot add a server or renew a certificate, and its internal TLS stops at the first expiry.

## Removing a cluster

With the operator, delete the `KingresCluster` first and the namespace after it: the Role that lets the operator finish lives in the namespace, so a namespace deleted first leaves the resource in `Terminating` with the finalizer `db.kingresdb.com/cleanup`. Then remove that finalizer by hand (`kubectl patch ... -p '{"metadata":{"finalizers":[]}}' --type=merge`); claims and Secrets are never touched by the operator either way. With the chart alone, `helm uninstall` leaves the claims, the Secrets and the Ingress hook; delete them with `kubectl` when the data is not wanted. The details are in `kingres/operator/README.md`.

**What stays, on purpose.** Besides the claims and the Secrets, the ConfigMaps `<name>-formation-record` and `<name>-ca` have no owner and stay after the `KingresCluster` (or the release) is deleted: they are the memory that a cluster was formed and the public part of its authority, and they belong with the claims. A cluster of the same name that starts later on **empty** volumes is therefore refused with `FormationRecordedButPodsEmpty` and is not set up again by itself (the guard against forming a second cluster over lost data); one that starts on the old claims adopts the old cluster. To make a new cluster of the same name, delete the claims, the Secrets of the old cluster **and** these two ConfigMaps first.

## Limits of the first version

OpenShift's restricted user numbers (the image runs as 10001), an ARM server image, an IPv6-only cluster, more than one cluster per namespace, one REST certificate per pod (the certificate is shared by the cluster's pods), volume expansion by the operator, a second volume for the WAL, and a Gateway API route for the console are not supported. The pod meets the Pod Security Standard "restricted" and was admitted under it on kind. Managed Kubernetes services are expected to work and are not tested by the project.


## Known limits of the first version (accepted)

- **Drift is found by a hash, not by comparing the live object.** The operator stores a hash of what it wants in an annotation of each object and rewrites the object only when the hash of the resource changes. A manual edit of a Service port or of the StatefulSet template is not undone until the resource changes (replicas have their own check). Do not edit the objects of the operator by hand; change the resource.
- **The operator pod has no NetworkPolicy of its own, and its metrics (:8080) and health (:8081) are plain HTTP without authentication.** Restrict them yourself where the network is shared. A policy that admits only your monitoring to the operator pod, in the namespace of the operator:

  ```yaml
  apiVersion: networking.k8s.io/v1
  kind: NetworkPolicy
  metadata: {name: kingres-operator, namespace: kingres-system}
  spec:
    podSelector: {matchLabels: {app.kubernetes.io/name: kingres-operator}}
    policyTypes: [Ingress]
    ingress:
      - from: [{namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: monitoring}}}]
        ports: [{port: 8080, protocol: TCP}]
      # the probes of the kubelet are not blocked by a policy; add 8081 only for your own checks
  ```

  The pods of the clusters only need the operator to reach them; nothing reaches the operator.
- **Replacing the CA has no overlap.** The operator renews its own CA (due at one third of its ten years) and then the leaf: `ca.crt` changes at once, pods serve the old leaf until their volume updates, and clients that trust the old CA must take the new `<name>-ca`. It is transient and years away.
- **Evidence.** The PostgreSQL 19 server image of the cluster tests was the released 0.2.0 image with the branch `kingresd` copied over it, and the chart Job was run on PostgreSQL 18 only; since 2026-12-10 the 0.4.0 images of PostgreSQL 19 ran on kind (the manual step, the operator upgrade, the client-Service certificate). Not proved: the image check pod on PostgreSQL 19 and storage classes other than the local provisioner. The operator's rights inside its namespace stay wide where Kubernetes cannot name them (create of StatefulSets, accounts and Secrets, `pods/log`): the optional admission policy narrows them.

- **The previous password of the operator is dropped only when every server is live.** After a rotation the key `previous` of `<prefix>-operator` is removed once every server of the catalog is live and has accepted a sign-in with the new password. While one is not live, each pass of 30 s opens one session on each live server that is listed before it; a server that is dead for good keeps the key until it is removed from the cluster (the key holds an old password of an account that signs in with the new one only, so it is a leftover, not a way in; delete it by hand if you must).

## What is tested, and what is not

Offline: `helm lint`, the render tests (refusals, security context, probes, no secret in a ConfigMap, the major of every image, the quota, the network objects, the Ingress, the setup-token script) and `kubeconform` against Kubernetes 1.35 to 1.37 (`kingres/deploy/test/chart/run.sh`); for the operator, unit tests with the fake client and the CRD with its CEL rules run through the machinery of the API server. On clusters (kind, k3d; CLUSTER-TEST-RECORD.md): the formation, scaling, an Ingress controller, the pod security admission and the network policy. The operator upgrade (kind, 2026-12-10, PostgreSQL 18 and 19: see "Upgrade by the operator"). Not run: storage classes other than the local provisioner.
