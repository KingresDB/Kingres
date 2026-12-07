<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# KingresDB on Kubernetes

> **Step-by-step instructions (install, first sign-in, connecting applications, scaling, manual upgrade, removal, troubleshooting, every value and field) are in [kubernetes-howto.md](kubernetes-howto.md).** This page is the reference: the model, the limits and what was tested. **The operator image `kingres/operator:0.3.1` (which both charts use, the Job of the chart and the operator Deployment) is on Docker Hub and on GitHub Packages (`ghcr.io/kingresdb/operator:0.3.1`) with every release from 0.3.1** (0.3.0's image was published afterwards, by hand). It can also be built from the source tree of the tag (`bash kingres/operator/scripts/build-image.sh`).

> **Released in 0.3.0 (2026-12-05), corrected in 0.3.1 (2026-12-07). There is no console or operator upgrade on Kubernetes in 0.3.0 or 0.3.1: use the manual procedure (see "Upgrade" below).** This page describes the Helm chart `kingres-cluster` and the operator of phase 21 as they are in the source of the tags `kingres-0.3.1-pg18` and `kingres-0.3.1-pg19`. Both have run on clusters (kind 1.35 and 1.37, k3d) with images built from the branch for PostgreSQL 18: the formation, scale-up and scale-down, the finalizer, the operator and its Job killed, a stopped node, Pod Security "restricted", the network policy, ingress-nginx and Traefik. **Not proved:** the packaging of PostgreSQL 19 (the pg19 server image of the tests was the released 0.2.0 image with the branch `kingresd` copied over it), storage classes other than the local provisioner, and any upgrade (the operator answers `UpgradeUnsupported`; the update run by the operator is not part of 0.3.0, and upgrades on Kubernetes are manual). The server images are the release images (`kingres/kingres:0.3.1-pg18` and `kingres/kingres:0.3.1-pg19`); the charts are in the source tree of the tags and, from 0.3.1, also OCI artifacts on GitHub Packages (see below); there is no chart repository. The evidence is in `kingres/deploy/test/chart/CLUSTER-TEST-RECORD.md`; the design is [design/kubernetes-phase21.md](../design/kubernetes-phase21.md); the files are in `kingres/deploy/helm/kingres-cluster/` and `kingres/operator/`.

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

`kingres-cli` uses the same address with `KINGRES_URL=https://localhost:8091` and `KINGRES_CA_FILE` set to the CA. PostgreSQL clients use the Service `kdb-client`, port 5432. **Two gates must both admit them:** the NetworkPolicy (`networkPolicy.clientSelectors`, the pods that may reach the port) and the network access rules of the cluster (the default rules admit loopback only; from 0.3.1 `initial.networkRules` adds a TLS password rule for a network when the cluster is made). The REST certificate has the names of `kdb-client` from 0.3.1, but PostgreSQL serves a certificate of the cluster's own CA with the pod names (`verify-full` against `kdb-client` does not work). See [kubernetes-howto.md](kubernetes-howto.md) section 5.3.

## Memory

The chart derives the quota of every server from the container limit: `floor(limit x 0.5 / (1 + standbys))`, at least 512 MiB. Since 0.3.0 `kingresd` reads the memory limit of the container (its cgroup) as the memory of the server (`/this-server/resources` `totalBytes`; checked on kind: a 2Gi limit on a node of 31 GB gives 2147483648). The chart sends the quota when a server forms or joins; neither the chart nor the operator changes it later, and a change of the limit restarts nothing by itself (check the quota after the restart). The use of the memory profiles of phase 20 inside a pod has not been tested.

## What the chart alone does not do

These are procedures for you; the operator will do them.

- **Scale down.** Drain and remove the server first (`kingres-cli server drain <id> --remove-when-done --wait`), then lower `servers` by exactly one with `helm upgrade`. A StatefulSet otherwise removes its highest pod without a drain. The claim stays; delete it yourself when you are sure.
- **Upgrade: there is no console or operator upgrade on Kubernetes in 0.3.0 or 0.3.1. Use the manual procedure below.** (Decided on 2026-12-03, the fallback R-P21-4 of the design: the update run of phase 19 for pods and the operator's update controller come later, together, planned for 0.4.0. The operator reports `UpgradeUnsupported` and changes nothing; the console's upgrade does not offer a cluster of pods.) A new chart version changes the template and restarts nothing (the update strategy is `OnDelete`). The procedure, for a chart or an operator cluster, one KingresDB version to the next of the same PostgreSQL major, after a backup and after pulling the new image on the nodes that host servers:
  1. Change the image of the StatefulSet (`kubectl set image sts/<name> kingresd=<new image>`, or `helm upgrade` with the new chart for a chart cluster; for an operator cluster change the image of the StatefulSet by hand and, afterwards, `spec.version` and `spec.image` to match). Nothing restarts.
  2. Delete the pods **one at a time, the server of the manager leader last** (the Servers page, or `isManagerLeader` in `GET /api/v1/servers`). After each one wait until the pod is Ready on the new image, every server is live, and every standby streams with a small lag; do not delete the next pod before.
  3. When every pod runs the new image, update the extensions as in [upgrade.md](upgrade.md): `ALTER EXTENSION ... UPDATE` in every database, on every primary instance of every server.
  4. Check that the alert `versionMismatch` is gone and every server is live.
  While the pods differ the cluster is mixed: see the mixed-version rules of [upgrade.md](upgrade.md) (distributed scans fail until the extensions are updated; no server is added or removed; no switchover). There is no rollback; the backup is the way back. The test `kingres/deploy/test/upgrade/test-upgrade.sh` runs exactly these steps on a cluster of pods (on kind with `run-kind.sh`).
- **A change of the memory limit** is restarted the same way.
- **A lost node.** A pod on an unreachable node stays `Terminating`; the chart never force-deletes it. Once you know the node is gone, taint it `node.kubernetes.io/out-of-service` (Kubernetes 1.28 and newer), or delete the node object. Failover is `kingresd`'s: it is off by default, so fail the groups over by hand or switch it on in the console.
- **Backup.** A snapshot of the volumes is not a backup of a cluster of several groups. A namespace is not a backup either: deleting it deletes the claims.

`helm uninstall` leaves the volume claims and the Secrets. Installing again with the same name in the same namespace adopts the cluster.

## The CA key

The first server holds the key of the certificate authority of the cluster. With the escrow on (the default; `initial.caKeyEscrow`), a sealed copy goes to the servers that can become the manager leader, but only once a standby of the map group is ready; until then the status of the operator says so. With the escrow off, copy `pki/ca.key` and `pki/revoked.json` off the cluster. Without the key a cluster cannot add a server or renew a certificate, and its internal TLS stops at the first expiry.

## Removing a cluster

With the operator, delete the `KingresCluster` first and the namespace after it: the Role that lets the operator finish lives in the namespace, so a namespace deleted first leaves the resource in `Terminating` with the finalizer `db.kingresdb.com/cleanup`. Then remove that finalizer by hand (`kubectl patch ... -p '{"metadata":{"finalizers":[]}}' --type=merge`); claims and Secrets are never touched by the operator either way. With the chart alone, `helm uninstall` leaves the claims, the Secrets and the Ingress hook; delete them with `kubectl` when the data is not wanted. The details are in `kingres/operator/README.md`.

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
- **Evidence.** The PostgreSQL 19 server image of the cluster tests was the released 0.2.0 image with the branch `kingresd` copied over it, and the chart Job was run on PostgreSQL 18 only; the packaging of PostgreSQL 19, storage classes other than the local provisioner and upgrades are not proved. The operator's rights inside its namespace stay wide where Kubernetes cannot name them (create of StatefulSets, accounts and Secrets, `pods/log`): the optional admission policy narrows them.

- **The previous password of the operator is dropped only when every server is live.** After a rotation the key `previous` of `<prefix>-operator` is removed once every server of the catalog is live and has accepted a sign-in with the new password. While one is not live, each pass of 30 s opens one session on each live server that is listed before it; a server that is dead for good keeps the key until it is removed from the cluster (the key holds an old password of an account that signs in with the new one only, so it is a leftover, not a way in; delete it by hand if you must).

## What is tested, and what is not

Offline: `helm lint`, the render tests (refusals, security context, probes, no secret in a ConfigMap, the major of every image, the quota, the network objects, the Ingress, the setup-token script) and `kubeconform` against Kubernetes 1.35 to 1.37 (`kingres/deploy/test/chart/run.sh`); for the operator, unit tests with the fake client and the CRD with its CEL rules run through the machinery of the API server. On clusters (kind, k3d; CLUSTER-TEST-RECORD.md): the formation, scaling, an Ingress controller, the pod security admission and the network policy. Not yet: an update (phase 19), storage classes other than the local provisioner, the packaging of PostgreSQL 19.
