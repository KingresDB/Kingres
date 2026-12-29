<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Running KingresDB on Kubernetes: the how-to guide

This is the step-by-step guide for people who run Kubernetes and have not used KingresDB before. It covers releases **0.4.x to 0.6.x** (0.6.1 is the current release; the parts about older releases say which release they describe). The reference that goes with it, the decisions and what was tested, is [kubernetes.md](kubernetes.md); the design is [design/kubernetes-phase21.md](../design/kubernetes-phase21.md).

**How far this guide has been run.** The chart and the operator were run on kind 1.35 and 1.37 and on k3d with images built from the branch (the record is [../../deploy/test/chart/CLUSTER-TEST-RECORD.md](../../deploy/test/chart/CLUSTER-TEST-RECORD.md)). The values, the object names, the refusals and the field tables below were read from the files of the tag and checked with `helm lint` and `helm template` (Helm 3.22.1). The quick start of section 3 (a 0.3.0 operator and cluster), the 0.3.1 changes (the client names in the REST certificate, the kept bootstrap Secret, `initial.networkRules`), the chart-path install of 4.2 and the node drain of 6.5 were run on kind 1.37.0 on 2026-12-06, with images built from the branch of the 0.3.1 fixes; where a statement says **checked**, it was seen in that run. The quick start of section 3 was run with 0.3.0 and is shown with the 0.4.0 tags without being repeated; no pull of the published 0.4.0 images and no clone of the 0.4.0 tag was run. The manual step from 0.3.1 into 0.4.0 (section 7) was run on kind on PostgreSQL 18 and 19 on 2026-12-10; the operator upgrade is in [kubernetes.md](kubernetes.md). A step marked **[not run]** is written from the code and the test scripts and was not run by itself; read it as a plan and check the first result.

| Part | What it answers |
|---|---|
| [1. What runs where](#1-what-runs-where) | The pieces, their names and their ports |
| [2. Before you start](#2-before-you-start) | Versions, storage, memory, the images, the source tree, the two ways to install |
| [3. Quick start on kind](#3-quick-start-on-kind) | A three-server cluster on your laptop in about ten commands |
| [4. Install on a real cluster](#4-install-on-a-real-cluster) | The operator path, the chart path, TLS, the CA key |
| [5. Sign in and connect](#5-sign-in-and-connect) | Console, `kingres-cli`, applications |
| [6. Day 2](#6-day-2) | Scaling, configuration, failover, node drain, backups, metrics, logs |
| [7. Upgrade (manual into 0.4.0, by the operator after)](#7-upgrade-manual-into-040-by-the-operator-from-040) | The operator's upgrade, the manual procedure, and 0.3.0 to 0.3.1 |
| [8. Remove a cluster, keep or lose the data](#8-remove-a-cluster-keep-or-lose-the-data) | Uninstall in both paths |
| [9. When something is wrong](#9-when-something-is-wrong) | Symptoms, causes, commands |
| [10. Field reference](#10-field-reference) | Every value of both charts and every field of the resource |
| [11. Known limits on Kubernetes](#11-known-limits-on-kubernetes) | What it does not do yet |

---

## 1. What runs where

**One pod is one KingresDB server.** Inside the pod `kingresd` (the control plane) runs the PostgreSQL instance of the server's own shard group and the standbys of the other servers' groups, as it does on a machine. Kubernetes starts, stops and places pods. `kingresd` stays the only authority over the cluster: leases, fencing, failover, standbys, membership, the settings of PostgreSQL. The chart and the operator only make Kubernetes objects and ask `kingresd` over REST for the rest. They never promote a standby, never restart an instance, and never delete a volume claim.

```mermaid
flowchart LR
  subgraph ns_op["namespace kingres-system (any name)"]
    OP["Deployment kingres-operator<br/>(optional)"]
  end
  subgraph ns_db["namespace db (one cluster per namespace)"]
    CR["KingresCluster kdb<br/>(operator path)"]
    subgraph sts["StatefulSet kdb (OnDelete, Parallel)"]
      P0["pod kdb-0<br/>kingresd + PostgreSQL<br/>PVC data-kdb-0"]
      P1["pod kdb-1<br/>PVC data-kdb-1"]
      P2["pod kdb-2<br/>PVC data-kdb-2"]
    end
    HL["Service kingres-hl (headless)<br/>kdb-N.kingres-hl.db.svc"]
    CL["Service kdb-client :5432"]
    CO["Service kdb-console :8091 (HTTPS)"]
    SEC["Secrets: kdb-admin-bootstrap, kdb-operator,<br/>kdb-formation, kdb-rest-tls, kdb-rest-ca (CA key)"]
  end
  APP["your applications"] --> CL --> sts
  USER["you: browser, kingres-cli"] --> CO --> sts
  P0 <-->|"8092 internal, 5432 replication"| P1
  P1 <--> P2
  P0 <--> P2
  OP -->|"watches"| CR
  OP -->|"creates, and calls REST as k8s_operator"| sts
```

| Piece | What it is | Notes |
|---|---|---|
| StatefulSet `<name>` | The servers; pods `<name>-0 ... <name>-N` | `podManagementPolicy: Parallel`, `updateStrategy: OnDelete` (nothing restarts by itself), claims kept on delete and on scale-down |
| Container `kingresd` | The control plane, the console (served on 8091) and the PostgreSQL instances | Ports 8091 (REST and console, HTTPS only), 8092 (internal, between servers), 5432 (this server's instance), 6432 to 6531 (standbys of other groups) |
| Init container `seed-setup-token` | Writes the one-time setup token of an uninitialised server | Derived from the formation key; only while the server is empty |
| Service `kingres-hl` (headless) | The stable name of every server: `<name>-<n>.kingres-hl.<namespace>.svc` | This name is the **server id**. At most 63 characters; fixed name, so one cluster per namespace |
| Service `<name>-client` | Port 5432 of the ready pods | Applications use this |
| Service `<name>-console` | Port 8091 (HTTPS) of the ready pods, `sessionAffinity: ClientIP` | Console, REST API, `kingres-cli` |
| PersistentVolumeClaim `data-<name>-<n>` | `/var/lib/kingres`, every instance of the server | One per pod; never deleted by the chart or the operator |
| PodDisruptionBudget `<name>` | `maxUnavailable: 1` | The operator closes it to 0 while a server is dead or an operation runs |
| NetworkPolicy `<name>` | Ingress only | Servers among themselves; the operator; your selectors for 8091 and 5432 |
| Secrets `<prefix>-admin-bootstrap`, `-operator`, `-formation` | First administrator (read once, by the formation), the account `k8s_operator`, the root of the setup tokens | `<prefix>` is the cluster name unless you set another |
| Secrets `<name>-rest-tls` and, operator mode, `<name>-rest-ca` | The REST/PostgreSQL certificate; the **CA key of the REST certificate**, mounted by no pod | Not the same thing as the cluster's own CA key, see [4.5](#45-the-ca-keys) |
| ConfigMap `<name>-ca` | The public CA certificate for clients | Operator mode always; chart mode when `tls.caCert` is set |
| ConfigMap `<name>-formation-record` | How far the formation got | Kept on delete; it makes a new install adopt an old cluster |
| Deployment `kingres-operator` | The operator (optional) | Watches only the namespaces you list in `managedClusters`; no ClusterRole |
| Job `<release>-formation` | Chart path only: forms the cluster once | A Helm hook that runs `kingres-operator form` from the **operator image** |

---

## 2. Before you start

### 2.1 What you need

- **Kubernetes 1.35 or newer.** The chart says `kubeVersion: ">=1.35.0-0"`. Tested: kind 1.35.8 and 1.37.0, k3s 1.35.5 on k3d. Managed Kubernetes services are expected to work and are not tested by the project.
- **amd64 nodes.** The server image is amd64 only; the pods are pinned with `kubernetes.io/arch: amd64`. On an Apple-silicon laptop, kind nodes are arm64 and the pods will not start.
- **A storage class** with `ReadWriteOnce` volumes that honour `fsGroup` (the pod runs as uid and gid 10001). Tested only with kind's local-path provisioner. Network block storage is the normal choice in production, because a pod whose volume is bound to a node cannot move when the node is drained or lost (see [6.5](#65-node-drain-and-the-disruption-budget)).
- **A network plugin that enforces NetworkPolicy** (Calico, Cilium, and kind's default kindnet do). Without one, the policy is a no-op and only the setup token and TLS guard the pods.
- **Memory.** `resources.memory` is the container limit and request. The minimum the chart and the CRD accept is 1 GiB x (1 + standbys per group): 2 GiB with the default of one standby. Use 8 GiB or more for production, and size a pod for the worst case after a failover, when it carries more primaries than usual. A pod that is OOM-killed is a hard stop of every instance in it.
- **Storage.** One volume per server, at least `(1 + standbys) x data per group x 1.3`. The size has no default.
- **Pod Security.** The pods meet the "restricted" standard (non-root 10001, read-only root, no capabilities, `RuntimeDefault` seccomp) and were admitted in a namespace that enforces it. The operator pod meets it too.
- **One namespace per cluster, a short name.** The server id `<name>-<n>.kingres-hl.<namespace>.svc` may not exceed 63 characters and **cannot be changed**, so a cluster cannot be renamed. Use something like `kdb` in a namespace like `db`.
- Tools: `kubectl`, `helm` 3, `docker` (to build one image, below), `openssl` (chart path with your own certificate), `git`.

### 2.2 Choose PostgreSQL 18 or 19

`postgresMajor` is 18 or 19. It has no default (a cluster that was meant to be 19 must not start as 18 because a value was forgotten) and it **cannot change**: there is no move between majors. Both are released (0.3.0 is built for PostgreSQL 18.7 and 19.0). The 0.4.0 images of PostgreSQL 19 ran on kind on 2026-12-10 (the manual step from 0.3.1, the operator upgrade, the client-Service certificate with `verify-full`); earlier runs on 19 used the 0.2.0 image of 19 with the `kingresd` of the branch copied over it.

### 2.3 The images

| Image | Where it comes from |
|---|---|
| `kingres/kingres:<version>-pg18`, `kingres/kingres:<version>-pg19` | Docker Hub (also `latest-pg18`, `latest-pg19`; use the pinned tag: the chart refuses `latest` unless you set `image.allowMutableTag`) |
| `kingres/operator:<version>` | Docker Hub and GitHub Packages (`ghcr.io/kingresdb/operator`): **0.3.0** (published afterwards, from the tag `kingres-0.3.0-pg18`) and **every release from 0.3.1** (0.3.1 is published with the release). The same image serves PostgreSQL 18 and 19 |

The operator image is needed by the operator Deployment (operator path) and by the formation Job (chart path), so you need it either way. **Pull it** (the nodes do that by themselves from the default `image.repository` / `formation.image.repository`, which is `kingres/operator`; on kind or an air-gapped cluster pull it on your machine first and load it, below):

```sh
docker pull kingres/operator:0.6.1          # [not run]
```

Make it available to your nodes when they cannot pull from Docker Hub:

- on **kind**: `kind load docker-image kingres/operator:0.6.1 --name kingres` (section 3);
- on a **real cluster**: push it to your own registry (`docker tag kingres/operator:0.6.1 registry.example.com/kingres/operator:0.6.1 && docker push ...`) and point the charts at it: `--set image.repository=registry.example.com/kingres/operator` (operator chart) or `--set formation.image.repository=registry.example.com/kingres/operator` (cluster chart), plus `imagePullSecrets` if the registry needs them.

**Or build it yourself** from the source tree of the tag (a static binary in an empty image, about the size of the binary), for example to be sure of what is in it, or to run a tree that is not released. It needs the Go version that the release pins (`GO_VERSION` in `kingres/packaging/build/versions.env`, 1.27.4 for 0.3.0; `kingres/packaging/build/toolchain.sh` installs it), `git` and `docker`:

```sh
git clone --branch kingres-0.6.1-pg18 --depth 1 https://github.com/KingresDB/Kingres.git   # [not run]
cd Kingres
bash kingres/operator/scripts/build-image.sh --print-tags      # shows the tags it will make
bash kingres/operator/scripts/build-image.sh --arch amd64      # builds kingres/operator:0.6.1-amd64 (checked)
docker tag kingres/operator:0.6.1-amd64 kingres/operator:0.6.1
```

`--print-tags` prints `kingres/operator:0.6.1-amd64`, `-arm64` and the multi-architecture name (checked). The script is `bash`, not `sh`, and refuses a Go that is not the pinned one. Before 0.3.0 was published to Docker Hub, building it was the only way; a cluster that still does so works the same.

### 2.4 The charts are in the source tree, not in a repository

The charts are **not** published to a chart repository in 0.3.0; from 0.3.1 they are also OCI artifacts on GitHub Packages (see the reference). Install them from the source tree of the tag you run (the same clone as above):

```
kingres/deploy/helm/kingres-operator     # the operator and the CRD
kingres/deploy/helm/kingres-cluster      # a cluster without the operator
```

Use the tag of the version you want: the chart's `appVersion` (0.6.1) decides the default image tag `0.6.1-pg<major>`.

### 2.5 Two ways to install a cluster

| | Operator path | Chart path |
|---|---|---|
| You write | A `KingresCluster` resource | A values file for `kingres-cluster` |
| TLS | The operator makes its own CA and the REST certificate (`tls.mode: operator`), or uses cert-manager or your Secret | Your Secret or cert-manager (you must provide one) |
| The formation | The operator, as part of reconciling | A Helm hook Job, once after `helm install` |
| Scale up | Edit `spec.servers` | `helm upgrade --set servers=N` |
| Scale down | Edit `spec.servers` down by one; the operator drains the server first | **You** drain and remove the server first, then `helm upgrade` by exactly one |
| Delete | A finalizer removes what the operator made; claims and Secrets stay | `helm uninstall`; claims, Secrets and an Ingress hook stay |
| Needs a running operator | Yes, for changes; a stopped operator does not stop the cluster | No: only the operator **image** at install time |

Use the **operator path** unless you must have no controller in the cluster (then use the chart). A cluster that one path made is never taken over by the other: the operator never touches a chart-made cluster unless a person labels it, and a chart-made object in the namespace blocks the operator.

---

## 3. Quick start on kind

A three-server cluster of PostgreSQL 18 with the operator, on kind. It needs about 8 GiB of free memory for the nodes and the pods, and Docker. The kind node image is pinned in [../../deploy/test/chart/TOOLS.md](../../deploy/test/chart/TOOLS.md).

```sh
# 0. The source tree (the charts are in it) and the operator image (section 2.3)
git clone --branch kingres-0.6.1-pg18 --depth 1 https://github.com/KingresDB/Kingres.git && cd Kingres   # [not run]
docker pull kingres/operator:0.6.1                                  # [not run]; or build it: section 2.3

# 1. A kind cluster: one control plane and three workers (Kubernetes 1.37.0)
cat > kind.yaml <<'EOF'
kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
nodes:
  - role: control-plane
  - role: worker
  - role: worker
  - role: worker
EOF
kind create cluster --name kingres --config kind.yaml \
  --image kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5 --wait 240s
kind load docker-image kingres/operator:0.6.1 --name kingres        # the server image is pulled from Docker Hub by the nodes

# 2. The operator (it watches the namespace db)
kubectl create namespace kingres-system
kubectl create namespace db
helm install kop kingres/deploy/helm/kingres-operator -n kingres-system \
  --set 'managedClusters[0].name=kdb' --set 'managedClusters[0].namespace=db'
kubectl -n kingres-system rollout status deploy/kingres-operator --timeout=120s

# 3. The first administrator: make the Secret yourself, so you know the password
kubectl -n db create secret generic kdb-admin-bootstrap \
  --from-literal=admin-username=root_admin --from-literal=admin-password='choose-a-long-password-12+'

# 4. The cluster
cat <<'EOF' | kubectl apply -f -
apiVersion: db.kingresdb.com/v1alpha1
kind: KingresCluster
metadata: {name: kdb, namespace: db}
spec:
  servers: 3
  postgresMajor: 18
  version: "0.6.1"
  resources: {memory: 2Gi, cpu: "1"}
  storage: {size: 5Gi}
  replication: {standbysPerGroup: 1}
  tls: {mode: operator}
EOF
kubectl -n db get kingresclusters.db.kingresdb.com kdb -w      # Forming ... Ready, in about one to two minutes
```

The watch ends in `Ready`: the columns are `SERVERS`, `VERSION`, `PHASE` and `AGE`. In the test record the formation took 60 to 77 seconds on kind. Then:

```sh
kubectl -n db get pods,pvc,svc                                 # kdb-0..2 Running 1/1, data-kdb-0..2 Bound, kingres-hl, kdb-client, kdb-console
kubectl -n db port-forward svc/kdb-console 8091:8091           # leave it running; https://localhost:8091
```

In another terminal, check the cluster with the SQL client inside a pod (loopback is allowed by the default network rules):

```sh
kubectl -n db exec -it kdb-0 -c kingresd -- env PGPASSWORD='choose-a-long-password-12+' \
  psql -h 127.0.0.1 -p 5432 -U root_admin postgres -c 'select 1'      # the client in the image is psql, not kingres-psql (checked)
```

Open `https://localhost:8091` in a browser (the certificate has the name `localhost`; your browser will warn until you trust the CA, [5.1](#51-the-console)), sign in as `root_admin`, and look at the Servers page: three servers, all live. Remove everything with `kind delete cluster --name kingres`.

For a single-node kind cluster, drop the `worker` lines; the default `antiAffinity: preferred` lets all three pods share the node (a trial only).

---

## 4. Install on a real cluster

### 4.1 Operator path

**1. Install the operator** in a namespace of its own and list every cluster it may manage. RBAC cannot limit a Secret by label, so the operator is given `get`, `update` and `delete` on the Secrets of **the listed clusters, by name**, and nothing on a cluster you do not list:

```sh
kubectl create namespace kingres-system
kubectl create namespace db
helm install kop kingres/deploy/helm/kingres-operator -n kingres-system -f - <<'EOF'
managedClusters:
  - name: prod            # the name of the KingresCluster
    namespace: db         # default: the namespace of the release
    secretPrefix: prod    # default: the name; must equal spec.auth.secretPrefix if you set one
image:
  repository: registry.example.com/kingres/operator     # your registry (section 2.3)
EOF
```

The chart installs the CRD `kingresclusters.db.kingresdb.com` (as a template, `crds.install: true`; set it to `false` and `kubectl apply --server-side -f kingres/operator/config/crd/bases/db.kingresdb.com_kingresclusters.yaml` yourself if you manage CRDs separately), a Deployment with one replica (leader election by a Lease, so a second replica would only stand by), a ServiceAccount, and a Role and RoleBinding in each namespace of a listed cluster. There is no ClusterRole. A cluster that is not listed is not managed until you `helm upgrade` with a longer list. The options of the operator chart ([10.3](#103-the-operator-chart-kingres-operator)): `ingress.enabled` (verbs for the console Ingress, off), `certManager.enabled` (verbs for Certificates), `admissionPolicy.enabled` (an optional ValidatingAdmissionPolicy that narrows what the operator can mount).

**What the operator's rights really allow.** An operator that may write StatefulSets, delete pods and read `pods/log` can run any pod in its namespace and read any Secret of that namespace back. The namespace is its trust boundary: one namespace per cluster, and treat a person who can create a `KingresCluster` there as a person who can run pods there.

**2. Make the Secrets you care about.** The operator makes any that are missing, with random values. **Up to 0.3.0 the operator deleted the first-administrator Secret it made as soon as the formation was complete**, so its password was lost to you unless you read it in the minute the formation took; **from 0.3.1 it keeps that Secret** (see 5.1: read it, change the password, delete the Secret yourself). Either way, making it yourself is the clean way, because you then choose and know the password:

```sh
kubectl -n db create secret generic prod-admin-bootstrap \
  --from-literal=admin-username=root_admin --from-literal=admin-password="$(openssl rand -base64 24)"
```

(12 to 1024 characters; the user name may not start with `kingres` or `pg_` and may not be `postgres`.) A Secret you made is never changed or deleted by the operator. Delete it yourself after you changed the password in the console. `<prefix>-operator` (the password of the account `k8s_operator`, which holds `kingres_admin`) and `<prefix>-formation` (the root of the setup tokens) are made by the operator if absent and are **never made again after the formation**: if you delete one, the resource becomes `Blocked` (`SecretMissing`) and says how to restore it. Keep them in your backups of Secrets.

**3. Write the resource.** The required fields are `servers`, `postgresMajor`, `version`, `resources.memory` and `storage.size`. The server image is `<image.repository>:<version>-pg<postgresMajor>` (`kingres/kingres` by default). A production example:

```yaml
apiVersion: db.kingresdb.com/v1alpha1
kind: KingresCluster
metadata: {name: prod, namespace: db}
spec:
  servers: 3
  postgresMajor: 18
  version: "0.6.1"
  resources: {memory: 8Gi, cpu: "2"}
  storage: {size: 200Gi, className: fast-ssd}
  replication: {standbysPerGroup: 1}
  scheduling: {antiAffinity: required, topologySpread: true}
  tls: {mode: operator}                  # operator | certManager | secret
  initial: {durability: sync, autoFailover: false, caKeyEscrow: true}
  networkPolicy:
    clientSelectors:                     # who may reach PostgreSQL (5432)
      - namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: apps}}
```

```sh
kubectl apply -f prod.yaml
kubectl -n db get kingresclusters.db.kingresdb.com prod -w
kubectl -n db get kingresclusters.db.kingresdb.com prod -o jsonpath='{.status.phase}{"\n"}'
```

**4. Watch the formation.** `status.phase` goes `Forming`, then `Ready`. `Ready` means `kingresd` says every server is live and every pod is ready. Other phases: `Degraded` (a server is not live; a failover is running), `Scaling`, `Updating` (not used in 0.3.x), `Blocked` (the resource or its surroundings are wrong; the condition `Blocked` has a reason and a message). The details: `kubectl -n db describe kingresclusters.db.kingresdb.com prod` (conditions, events), `status.servers` (each server's pod and state, and which one is the manager leader), `status.formation.phase`, `status.alerts`. The resource name has no short form; always write `kingresclusters.db.kingresdb.com`.

What the operator checks for you, and refuses with `Blocked`: `servers` of 2 without `acceptTwoServers`; a memory below 1 GiB x (1 + standbys); a server id longer than 63 characters; a second `KingresCluster` in the namespace (`NamespaceInUse`); a change of `postgresMajor` or `image.variant`; a lowered `storage.size`; a change of `replication` or `initial` after the formation; a drop of `servers` by more than one at a time; an `initial.networkRules[].source` that is not a network of at least /8 (IPv4) or /32 (IPv6), has host bits, or overlaps `::/8` (`0.0.0.0/0`, `::1/128`, `10.244.1.5/16`, `::/0`, `10.0.0.0/7` and `::ffff:10.0.0.0/104` were each refused with the condition `Blocked`, reason `InvalidSpec`, naming the rule, and nothing was created: checked; the API server itself refuses only more than 16 rules and a text that is not of the form address/length); a console Ingress without class, host, TLS Secret, `allowedSourceRanges` and `trustedProxyRanges`. The CRD itself refuses most of these when you `kubectl apply`.

### 4.2 Chart path

**1. The Secrets**, so that Helm never sees a value:

```sh
kubectl create namespace db
kubectl -n db create secret generic prod-admin-bootstrap --from-literal=admin-username=root_admin --from-literal=admin-password="$(openssl rand -base64 24)"
kubectl -n db create secret generic prod-operator --from-literal=password="$(openssl rand -base64 24)"
kubectl -n db create secret generic prod-formation --from-literal=key="$(openssl rand -base64 48)"    # at least 43 characters
```

`auth.generate: true` makes the Secrets for you, for a trial only: it fails on `helm template` and on a dry run, and the generated values sit in Helm's release Secret.

**2. A certificate for the REST port.** The chart never serves plain HTTP. Either use cert-manager (`tls.certManager.enabled: true` with `issuerRef`; the Secret must carry `ca.crt`) or make a Secret yourself of type `kubernetes.io/tls` that also holds `ca.crt`. The names it must cover (release `kdb`, namespace `db`): `localhost`, `*.kingres-hl.db.svc`, `kingres-hl.db.svc`, `kdb-console`, `kdb-console.db`, `kdb-console.db.svc`; and, if you want them, the names of the client Service, `kdb-client`, `kdb-client.db` and `kdb-client.db.svc` (the certificates that cert-manager or the operator make carry them from 0.3.1; they are not what PostgreSQL clients verify, [5.3](#53-applications)). A throw-away CA and certificate with openssl (checked):

```sh
NS=db; REL=kdb
openssl ecparam -name prime256v1 -genkey -noout -out ca.key
openssl req -x509 -new -key ca.key -sha256 -days 3650 -subj "/CN=kingres-$REL-ca" -out ca.crt
openssl ecparam -name prime256v1 -genkey -noout -out tls.key
openssl req -new -key tls.key -subj "/CN=kingres-$REL" -out tls.csr
cat > san.cnf <<EOF
subjectAltName=DNS:localhost,DNS:*.kingres-hl.$NS.svc,DNS:kingres-hl.$NS.svc,DNS:$REL-console,DNS:$REL-console.$NS,DNS:$REL-console.$NS.svc,DNS:$REL-client,DNS:$REL-client.$NS,DNS:$REL-client.$NS.svc
extendedKeyUsage=serverAuth
EOF
openssl x509 -req -in tls.csr -CA ca.crt -CAkey ca.key -CAcreateserial -days 825 -sha256 -extfile san.cnf -out tls.crt
kubectl -n $NS create secret generic prod-rest-tls --type=kubernetes.io/tls \
  --from-file=tls.crt --from-file=tls.key --from-file=ca.crt                # checked
```

The certificate is **one for the whole cluster** (a StatefulSet template cannot name a different Secret for each pod). Keep `ca.key` somewhere safe and off the cluster: you need it to issue the next certificate.

**3. A values file.** The required values have no default:

```yaml
# values.yaml
postgresMajor: 18
servers: 3
resources: {memory: 8Gi}
storage: {size: 200Gi}
auth: {existingSecret: prod}            # the prefix of the three Secrets above
tls: {existingSecret: prod-rest-tls}
scheduling: {antiAffinity: required}
networkPolicy:
  clientSelectors:
    - namespaceSelector: {matchLabels: {kubernetes.io/metadata.name: apps}}
formation:
  image: {repository: registry.example.com/kingres/operator}     # your registry (section 2.3)
```

**4. Install.**

```sh
helm lint kingres/deploy/helm/kingres-cluster -n db -f values.yaml
helm install kdb kingres/deploy/helm/kingres-cluster -n db -f values.yaml --timeout 15m
kubectl -n db get job,pods -l app.kubernetes.io/instance=kdb
```

The pods start empty (uninitialised). `helm install` returns after the hook Job `kdb-formation` has run: it initialises server 0 with its derived setup token and the first administrator, adds the others one at a time (each with its certificate pin read through two independent channels that must agree), applies the `initial` values once, and records the result in the ConfigMap `kdb-formation-record`. It takes about 30 seconds on kind. If the Job fails, `kubectl -n db logs job/kdb-formation` says why, and `helm upgrade` with the same values runs it again; it resumes.

The chart **refuses to render**, with a message that says what to set, when: the major is missing or not 18 or 19; the memory or storage size is missing; the memory is below the minimum or has a suffix other than Mi, Gi or Ti; there is no `auth.existingSecret` or `auth.generate`; there is no TLS source; `servers` is 2 without `acceptTwoServers`; the longest server id exceeds 63 characters; the image tag does not carry the major or moves (`latest`); `terminationGracePeriodSeconds` is below 150; `extraEnv` touches a setting the chart owns; the console Ingress lacks what it needs; or `initial.networkRules` has more than 16 rules, or a `source` that is not a network of at least /8 (IPv4) or /32 (IPv6) or that overlaps `::/8` (checked: `0.0.0.0/0`, `::1/128` and 17 rules are refused by `helm template`). A network with host bits set in `initial.networkRules[].source` is refused too, with a message that names the value and the network to write: `initial.networkRules[0].source "10.244.1.5/16" has host bits set: write the network 10.244.0.0/16`. (Before 0.4.0 the chart rendered `10.244.1.5/16`, `kingresd` refused the setup request in the formation Job, and the log said only `initCluster: 400 validation_failed`; the Job retried until its `backoffLimit`, the pods stayed empty and the record stayed `Initiating`. If a setup request is refused now, the log of the Job names the field and the reason, for example `/networkRules/0/address: has host bits set: write the network (10.244.0.0/16)`; `helm upgrade` with the corrected network runs the Job again and forms the cluster.) The operator refuses `initial.networkRules` with host bits with `Blocked` and the reason. `ingress.console.trustedProxyRanges` and `ingress.console.allowedSourceRanges` with host bits are **not** refused, because `kingresd` and nginx have always masked them and an existing install must keep working: the chart renders the network (`10.42.7.9/16` becomes `10.42.0.0/16`) and prints a warning in its notes that names the value and the network it used; the operator passes the network on and sets the condition `RangesMasked` (reason `HostBitsMasked`) on the resource. Write the network in your values to clear the warning. `helm template` or `helm lint` shows these without a cluster (for example, with no values: `missing property 'postgresMajor'`; with `servers=2`: `servers: 2 cannot survive the loss of one server; use 3, or set acceptTwoServers: true`; with `image.tag=latest`: `image.tag "latest" does not carry the major: it must contain -pg18`). On `helm upgrade` against a live cluster it also refuses to change the major or the image variant and to lower `servers` by more than one.

### 4.3 Sizes and choices

| Choice | Setting | Advice |
|---|---|---|
| Number of servers | `servers` (1 to 99) | **3** for anything that matters. 1 has no standby (trial). 2 is refused unless `acceptTwoServers`: two servers cannot survive the loss of one and have no majority for an automatic failover |
| Standbys per group | `replication.standbysPerGroup` (0 to 8, default 1) | 1 gives every group a standby on another server. Applied once at the formation; the memory minimum rises with it |
| Durability | `initial.durability` (`sync` default, `async`) | `sync` waits for a standby; applied once, changed later in the console |
| Memory | `resources.memory` | 8 GiB or more. The server memory quota is derived once as `floor(limit x 0.5 / (1 + standbys))`, at least 512 MiB, and given to the cluster when the server forms or joins. `kingresd` reads the container limit as the server's memory |
| Storage | `storage.size`, `storage.className` | The size cannot be lowered and the operator does not grow a claim. There is no CPU limit by default (a limit throttles PostgreSQL); set `cpuLimit` only if you must |
| Spread | `scheduling.antiAffinity: required`, `topologySpread: true` | `required` puts each server on its own node (hostname) and leaves a pod `Pending` if there are too few nodes; the zone spread is `ScheduleAnyway` |
| Automatic failover | `initial.autoFailover` (false) | Off by default, as in the product. Switch it on in the console when you accept it ([6.4](#64-failover-in-kubernetes)) |

### 4.4 TLS in the operator path

| `tls.mode` | What happens |
|---|---|
| `operator` (default) | The operator makes a CA (Secret `<name>-rest-ca`, with the CA key, mounted by no pod), a leaf certificate (Secret `<name>-rest-tls`) and the public CA (ConfigMap `<name>-ca`). It renews the leaf; the status condition `CertificateExpiring` appears 30 days before the leaf expires. `kingresd` reloads the new certificate without a restart (checked on kind: about 40 seconds after the Secret changed, same pod, no restart; the Secret volume itself takes up to about a minute to update) |
| `certManager` | Needs `certManager.enabled=true` on the operator chart and `tls.issuerRef.name`. The operator makes the Certificate `<name>-rest`; the issuer must put `ca.crt` in the Secret. Without the verbs the resource is `Blocked` and says so |
| `secret` | You provide the Secret `tls.secretName` (`tls.crt`, `tls.key`, `ca.crt`) and list it in `managedClusters[].tlsSecretName` of the operator chart. The operator does not renew it |

`tls.extraDnsNames` adds names to the certificate (in `operator` and `certManager` modes). Replacing the CA of the operator has no overlap: `ca.crt` changes at once, and a client that trusts the old CA must take the new `<name>-ca`. It is due at one third of its ten years.

### 4.5 The CA keys

There are two different things, and both matter.

1. **The cluster's own certificate authority** (made by `kingresd` at the formation) signs the internal certificates the servers use among themselves. Its key, `pki/ca.key` (with `pki/revoked.json`), lives on the **manager leader** only (`/var/lib/kingres/pki/` in its pod). Without it a cluster cannot add a server or renew a server certificate, and its internal TLS stops at the first expiry. With the **escrow on** (`initial.caKeyEscrow`, the default in both paths), a sealed copy goes to the servers that can become the manager leader, but only once a standby of the map group is ready. Until then the operator sets the condition `CaKeyNotEscrowed`. Check it with `kingres-cli api call getCaEscrow` (state `complete`). With the escrow **off**, copy the two files off the cluster yourself:

   ```sh
   kubectl -n db exec kdb-0 -c kingresd -- cat /var/lib/kingres/pki/ca.key > ca.key.backup      # checked (the file starts with BEGIN EC PRIVATE KEY); run it on the pod of the manager leader; the file is a secret
   ```

2. **The CA of the REST certificate** (operator mode: Secret `<name>-rest-ca`; chart mode: yours). Losing it means you cannot renew the REST certificate with the same trust anchor; clients then need a new CA. Back the Secret up with the rest of your Secrets, and in chart mode keep your own `ca.key`.

---

## 5. Sign in and connect

### 5.1 The console

The console and the REST API are one origin on port 8091, HTTPS only. You reach it with a port-forward, a Service of type `LoadBalancer`/`NodePort` (`services.console.type`), or the console Ingress.

```sh
kubectl -n db port-forward svc/kdb-console 8091:8091        # https://localhost:8091
```

The certificate carries the name `localhost`, so a port-forward verifies. Get the CA to trust:

```sh
# operator path, and chart path with tls.caCert set:
kubectl -n db get configmap kdb-ca -o jsonpath='{.data.ca\.crt}' > ca.crt
# chart path with your own Secret:
kubectl -n db get secret prod-rest-tls -o jsonpath='{.data.ca\.crt}' | base64 -d > ca.crt
```

Sign in as the user of `<prefix>-admin-bootstrap` (`root_admin` unless you changed `auth.adminUsername`) with its password: `kubectl -n db get secret prod-admin-bootstrap -o jsonpath='{.data.admin-password}' | base64 -d`. Then **change the password in the console** (Security, Roles) and delete the Secret: it is read only during the formation. The first administrator is a normal `kingres_admin`.

**Does the Secret still exist?** If you made `<prefix>-admin-bootstrap` yourself, it is yours and the operator never changes or deletes it. If the operator made it (you did not), then **from 0.3.1 it is kept** and the condition `Formed` says where it is (`kubectl -n db get kingresclusters.db.kingresdb.com prod -o jsonpath='{.status.conditions[?(@.type=="Formed")].message}'`; checked, it reads "the cluster is formed; the first administrator's password is in the Secret kdb-admin-bootstrap (made by the operator and kept): sign in, change the password, then delete the Secret"), so you cannot lose the password by not reading it in time. **In 0.3.0 the operator deleted that Secret when the formation completed**, and the generated password was lost. On such a cluster the account `k8s_operator` is the way in (it is a `kingres_admin` and its password is in `<prefix>-operator`; checked: `kingres-cli login --user k8s_operator` works, and `kingres-cli api call updateRole --path roleName=root_admin --data @newpw.json` with `{"password": "..."}` sets a new password for `root_admin`, after which the old password is refused): sign in as it, set a new password for `root_admin` or make another administrator, and then stop using `k8s_operator` by hand. Or make the Secret yourself before the first formation. Kept does not mean safe: the Secret holds the password of a `kingres_admin` in clear text (base64) in etcd, so delete it once the first sign-in works and the password is changed. A Secret is only base64 and anyone who may read Secrets of the namespace can sign in as an administrator, so change the password and delete the Secret once you have signed in. The same holds for `<prefix>-operator` (the account `k8s_operator`, also a `kingres_admin`).

You never need the **setup token** on Kubernetes: the chart and the operator derive it from the formation key and use it themselves (`hex(SHA-256("kingres-setup-token/1" 0x00 key 0x00 server-id))`), and the init container writes it only while a server is empty. The setup calls are refused by `kingresd` once the server is part of a cluster.

The account **`k8s_operator`** (password in `<prefix>-operator`) is a `kingres_admin` too, and every call it makes is audited under that name. Anyone who can read that Secret can sign in as an administrator: protect Secret access with Kubernetes RBAC. If you lose the password of `root_admin`, another administrator, or `k8s_operator`, can set a new one (the Security page; the call `updateRole` was checked with `k8s_operator`, see above).

**The console behind an Ingress** is off by default and needs a lot of values on purpose (see the `ingress` values in [10.1](#101-the-cluster-chart-kingres-cluster) and `spec.services.console.ingress` in [10.2](#102-the-kingrescluster-resource)): a class, a host, a TLS Secret, `allowedSourceRanges` (enforced by the preset, or you say you enforce them outside), `trustedProxyRanges` (the pods of the controller, no wider than /8; otherwise every browser behind the Ingress shares one address in the sign-in limit), and, with the network policy, the controller selector. Presets `nginx` and `traefik` were tested on ingress-nginx v1.15.1 and Traefik 3.6. The Ingress is made only after the formation is complete. In chart mode it is a Helm hook: `helm uninstall` does not remove it.

### 5.2 `kingres-cli`

`kingres-cli` is the command-line client of the same REST API. It is in the image and the Debian package, and builds for Linux, macOS and Windows (`go build ./cmd/kingres-cli` in `kingres/control-plane`). To get it out of the image (checked; it is in `/opt/kingres/bin`, not in `/usr/bin`):

```sh
docker create --name kc kingres/kingres:0.6.1-pg18 && docker cp kc:/opt/kingres/bin/kingres-cli ./kingres-cli && docker rm kc
```

Sign in through the port-forward of 5.1:

```sh
kingres-cli login --url https://localhost:8091 --ca-file ca.crt --user root_admin     # asks for the password
kingres-cli cluster status
kingres-cli server list
```

For a script: `KINGRES_URL`, `KINGRES_CA_FILE` and `KINGRES_TOKEN` (or `--token-file`) replace the config file. **A session belongs to the server that issued it:** the port-forward to a Service keeps to one pod; if that pod is replaced, sign in again. (Seen on a new chart cluster of three servers: `kingres-cli network show` through a port-forward to `kdb-1` and `kdb-2` answered 503 `The local PostgreSQL instance is not available`, and to `kdb-0`, the manager leader, it answered; the log of `kdb-1` said the same about the local instance; the cause was not investigated, and no rebalance had been run. If a page answers 503 on one pod, port-forward to the pod of the manager leader, `kubectl -n db port-forward pod/kdb-0 8091:8091`.) The server ids on Kubernetes are the pod names, for example `kdb-2.kingres-hl.db.svc`. The reference is [../../control-plane/cmd/kingres-cli/README.md](../../control-plane/cmd/kingres-cli/README.md).

### 5.3 Applications

- **Where:** the Service `<name>-client`, port 5432 (`kdb-client.db.svc.cluster.local` from inside the cluster). It lists the **ready** pods. A connection lands on any server's own primary instance, and the sharding extension routes the statement to the groups that hold the rows, so every server accepts every statement. A connection to a primary that fails over is closed, as with any failover: reconnect.
- **Allow the pods in the NetworkPolicy.** Only the peers you list in `networkPolicy.clientSelectors` (chart) or `spec.networkPolicy.clientSelectors` (resource) can reach 5432. A selector with only a `podSelector` selects pods of the cluster's own namespace; add a `namespaceSelector` for another namespace. Another sign of this problem is a connection that hangs and never gets a refusal.
- **Allow the addresses in the network access rules.** This is the **second gate**, independent of the NetworkPolicy: a client that the NetworkPolicy lets through is still refused (`no pg_hba.conf entry`) unless a rule admits its address. The default rules of a new cluster admit **password logins from loopback only**. There are two ways to add the pod network:
  - **At the creation (from 0.3.1):** `spec.initial.networkRules` (resource) or `initial.networkRules` (chart): a list of `{source: <network>, description: <text>}`. Each entry becomes the rule `hostssl, all databases, all users, <network>, scram-sha-256` after the default rules: a **TLS** connection with a password from that network. The network must be of at least /8 (IPv4) or /32 (IPv6) and must be the network of the clients as the server sees them (the pod network of the application namespace; with `clientEntryPoint` off, the pod address of the client). Nothing is opened unless you list it. They are applied once, when the cluster is made (the setup request of the first server); a cluster that is already formed, including every cluster of 0.3.0, keeps its rules, and a later change of the list is refused. Example: `initial: {networkRules: [{source: 10.244.0.0/16, description: pods of the apps namespace}]}`. **Read this before you list a network:** a listed network can reach **every role** over TLS with a password, **the administrator accounts (`root_admin`, `k8s_operator`) and the service role included**, not only your application roles. List only narrow networks of trusted pods, use strong passwords, and give applications their own roles. Write the network without host bits (`10.244.0.0/16`, not `10.244.1.5/16`; the chart, the operator and the setup refuse it), and do not list a public range: the limits (at least /8 or /32; nothing that overlaps `::/8`, so no `::1` or IPv4-mapped form) allow public ranges, but they should be avoided. The NetworkPolicy still decides which pods may reach the port at all. **Checked on kind (operator path and chart path, with `10.244.0.0/16` and a NetworkPolicy that admits the namespace `apps`):** the cluster formed in 64 seconds; `kingres-cli network show` after the formation lists the loopback rules and then `hostssl, all, all, 10.244.0.0/16, scram-sha-256` with the description as its comment (revision 1); a pod of `apps` connected at once, with no step in the console, as `root_admin` with the password of the kept Secret, `sslmode=verify-ca` and the cluster CA (`ssl` true, TLSv1.3); the same client with `sslmode=disable` got `no pg_hba.conf entry for host "10.244.3.7", user "root_admin", database "postgres", no encryption`; a pod of another namespace timed out at the NetworkPolicy.
  - **Afterwards, in the console** (Security, Network access: a `host` or `hostssl` rule, databases `all`, users `all`, the address, method `scram-sha-256`), or with `kingres-cli network show` and `kingres-cli network set --revision N --rules @rules.json --yes` (the list is the complete one: the default loopback rules plus yours; checked). This is the only way on 0.3.0, where `initial.networkRules` is refused.
- **Users.** Create roles and databases in the console or with `kingres-cli role create ...` and `kingres-cli database create ...`; see [operator-guide.md](operator-guide.md) sections 2 and 3 for what a role needs. Do not use `root_admin` for applications.
- **TLS to PostgreSQL.** The PostgreSQL port does **not** use the certificate of the REST port. After the formation each server serves a certificate that the cluster's own certificate authority issued (CN and name `<pod>.kingres-hl.<namespace>.svc`, plus `localhost` and `127.0.0.1`; checked on kind: `openssl s_client -starttls postgres` on port 5432 shows the issuer `KingresDB cluster CA`). So to verify the server you need **that CA**, not `<name>-ca`: its public certificate is in every pod (`kubectl -n db exec kdb-0 -c kingresd -- cat /var/lib/kingres/pki/ca.crt > cluster-ca.crt`, checked; never copy `ca.key`). With it, `sslmode=verify-ca` works against the Service `kdb-client.db.svc` (checked) and `sslmode=verify-full` works against a **pod name**, `host=kdb-0.kingres-hl.db.svc` (checked). **From 0.4.0 `sslmode=verify-full` against the Service name works too**: the PostgreSQL server certificate also names the client Service (`kdb-client`, `kdb-client.<namespace>`, `kdb-client.<namespace>.svc`, `kdb-client.<namespace>.svc.cluster.local`), and a server gets the new names when its certificate is next issued or renewed (a renewal, a new server; to have them at once renew the certificate of each server, `renewServerCertificates`, after the pods run the 0.4.0 image). **In 0.3.0 and 0.3.1 `sslmode=verify-full` against the Service name `kdb-client` does not work**: the certificate has no name for the Service and the names of the PostgreSQL certificate cannot be extended from the chart or the resource (`tls.extraDnsNames` is for the REST certificate only); the error is `server certificate for "kdb-0.kingres-hl.db.svc" (and 2 other names) does not match host name "kdb-client.db.svc"`. In those releases use `verify-ca` with the cluster CA, or `sslmode=require` where encryption without a check of the server is enough. (Only the REST certificate, the one the console and `kingres-cli` verify, has the `-client` names from 0.3.1; the Service does not serve port 8091, so this matters only to a proxy that you put in front of REST.)
- **Test from inside a pod of your own** (needs the policy and the rule above):

  ```sh
  kubectl -n apps run psql --rm -it --restart=Never --image=kingres/kingres:0.6.1-pg18 \
    --labels=app=psql --command -- psql "host=kdb-client.db.svc user=app dbname=shop sslmode=require"     # checked: with the NetworkPolicy and the rule it connects, without them it times out or says no pg_hba.conf entry
  ```

- **Do not turn on `clientEntryPoint`.** It is off and changes what address rules mean (the instance then sees `127.0.0.1` as the client address).

---

## 6. Day 2

### 6.1 Scale out

**Operator path:**

```sh
kubectl -n db patch kingresclusters.db.kingresdb.com prod --type=merge -p '{"spec":{"servers":4}}'
kubectl -n db get kingresclusters.db.kingresdb.com prod -w
```

The operator raises the replicas and joins each new server (one `addServer` per server, after it read the pod's certificate pin through two channels). In the record a join took 22 to 56 seconds. A join is held while a failover or a rebalance is not idle (`ScaleHeld`).

**Chart path:** change `servers` in your values file and `helm upgrade kdb kingres/deploy/helm/kingres-cluster -n db -f values.yaml`. The post-upgrade Job joins the new pods.

**Then give the new server data.** An added server **owns no bucket**. Run a rebalance (console, Rebalance page; or `kingres-cli rebalance plan` and `kingres-cli rebalance start`, see [operator-guide.md](operator-guide.md) section 4). The operator and the chart never start one.

### 6.2 Scale in

**Operator path.** Lower `spec.servers` by **exactly one** (more is refused as `Blocked`):

```sh
kubectl -n db patch kingresclusters.db.kingresdb.com prod --type=merge -p '{"spec":{"servers":3}}'
```

The operator picks the highest server, asks `kingresd` to drain it (the buckets move away, standbys are rebuilt elsewhere), removes it from the cluster, and only then lowers the StatefulSet replicas. `status.scale` shows the step; phase `Scaling`. It waits while a failover or rebalance is busy (`ScaleHeld`), says why when the drain cannot start (`ScaleWaiting`, `ScaleBlocked`), and says `DrainStalled` after 10 minutes without progress. In the record a drain took 12 to 46 seconds on an empty cluster; with data it moves the data, which takes as long as the data needs.

**Chart path.** Drain and remove the server first, **then** lower `servers`; a StatefulSet otherwise removes its highest pod without a drain:

```sh
kingres-cli server drain-preview kdb-3.kingres-hl.db.svc
kingres-cli server drain kdb-3.kingres-hl.db.svc --remove-when-done --wait --wait-timeout 2h --yes
helm upgrade kdb kingres/deploy/helm/kingres-cluster -n db -f values.yaml --set servers=3
```

**In both paths the claim of the removed server stays** (`status.orphanedVolumes` lists it in operator mode). Delete it when you are sure: `kubectl -n db delete pvc data-kdb-3`. A server that is added again later should start from an empty claim.

### 6.3 Configuration changes

Which tool changes which setting:

| What | Where |
|---|---|
| PostgreSQL parameters, per cluster, group or server | Console, Configuration; `kingres-cli config apply --set cluster:max_connections=300 --wait` (some need a restart of the instances, which the console tells you) |
| Databases, roles, grants, network access, failover settings, rebalance, warm-up | Console or `kingres-cli`. **Not** the chart values or the resource |
| Image, memory, CPU, storage class, scheduling, `extraEnv` | The chart values or the resource. These change the **pod template**, which restarts nothing (`OnDelete`) |
| `initial.*`, `replication.*`, `postgresMajor`, `image.variant` | Applied once at the formation; a change afterwards is refused (`Blocked` in operator mode) or ignored (chart) |

A change of the template is applied by restarting the pods **by hand, one at a time, the manager leader's server last, waiting for the cluster to be healthy after each** (the loop in [7.2](#72-the-procedure)). The operator shows `RestartRequired` when the template differs from the running pods. A change of the memory limit is restarted the same way. The memory quota that was given to the cluster at the formation is not changed by the new limit; after the restart check the quota on the This server page and set it in the console if it should follow **[not run]**.

The chart `extraEnv` accepts `KINGRES_*` names that the chart does not own (the settings of `kingresd`); the resource has no such field in 0.3.x.

### 6.4 Failover in Kubernetes

**`kingresd` decides, not Kubernetes and not the operator.** Pods keep their name and their volume across a restart, so a pod that restarts comes back as the same server and its instances resume. A crashed or killed pod is restarted by the StatefulSet controller (it is recreated when deleted, even with `OnDelete`). Automatic failover is **off** by default (`initial.autoFailover: false`): switch it on in the console (Settings, or Replication) when you accept it, and read [operator-guide.md](operator-guide.md) section 6. With it on, a server that is lost has its groups failed over by the leader. Without it, fail the groups over by hand: `kingres-cli server failover SERVER --mode hard --dry-run`, then without `--dry-run`. In the test record a stopped node was failed over by `kingresd` with nothing paused; in a run on PostgreSQL 19 a failover paused for a connection during a DNS outage (0.2.3 and later repeat it by themselves).

**A lost node.** A pod on an unreachable node stays `Terminating`; neither the chart nor the operator force-deletes it. Once you know the node is gone, taint it `node.kubernetes.io/out-of-service:NoExecute` (Kubernetes 1.28 and newer) or delete the node object, and the pod is recreated elsewhere (if its volume can follow; a node-local volume cannot).

The operator **observes** and reports (`Degraded`, the server states, the alerts) and holds back joins and scale-downs while a failover is running. It never promotes, fences or restarts anything. If it is down, the cluster serves and fails over as before.

### 6.5 Node drain and the disruption budget

The PodDisruptionBudget allows **one** pod down at a time (`maxUnavailable: 1`, `unhealthyPodEvictionPolicy: IfHealthyBudget`). `kubectl drain` therefore evicts the pods of this cluster one by one, and refuses to go on while another is down. Each pod gets 180 seconds to stop (the stop of `kingresd` and its instances takes about 135 seconds at worst; a stop cut short is a crash recovery). The operator moves the budget to 0 while a server is dead or a failover or rebalance runs, and **returns it to 1 after 15 minutes of an unhealthy cluster** that nothing it knows can resolve; it says so with the condition `PdbOverrideNeeded` and a Warning event, and then a drain is allowed although a server is still down. Delete the budget if you want to decide by hand.

For planned maintenance of a node: first switch over the groups the server leads (`kingres-cli server failover SERVER --mode graceful`), wait for it, then `kubectl drain NODE --ignore-daemonsets` (add `--delete-emptydir-data`; the pods have an `emptyDir`). Checked on kind (chart path, three servers, the local-path provisioner): after `kingres-cli server failover kdb-0.kingres-hl.db.svc --mode graceful --yes` the manager leader moved to `kdb-1`; `kubectl drain kingres-worker3 --ignore-daemonsets --delete-emptydir-data` evicted `kdb-0` in 7 seconds; the pod was `Pending` (`FailedScheduling ... didn't match PersistentVolume's node affinity`), the budget allowed 0 disruptions, the cluster was `degraded` (`dead 1, live 2`) and `kdb-1` and `kdb-2` stayed running; after `kubectl uncordon` the pod was `Ready` again in about 100 seconds and the cluster `healthy`. The server list can show the drained server `running` for the first 30 seconds or so; trust `cluster status`. With node-local storage the pod stays `Pending` until the node is back; with network storage it moves (not tried).

### 6.6 Backups (physical and logical, by hand)

KingresDB 0.4.0 has a managed backup and restore (schedules, a WAL archive, point-in-time recovery; [operator-guide.md](operator-guide.md) section 7a); it is off until an administrator switches it on in the console or with `kingres-cli backup enable`, and it needs a repository (a directory or an S3-compatible bucket). A restore of a **cluster** is not available inside a container ([kubernetes.md](kubernetes.md)); the backup on pods was not run on Kubernetes for this release, so read [limitations.md](limitations.md) ("Backup and restore") before you rely on it. Releases before 0.4.0 have none of it. The manual ways below ([operator-guide.md](operator-guide.md) section 7) work on Kubernetes with the same tools:

- **A snapshot of the volumes is not a backup of a cluster of several groups**, and a namespace is not a backup: deleting it deletes the claims.
- **Physical:** `pg_basebackup -h SERVER-ADDRESS -U ROLE-WITH-REPLICATION -D DIR -X stream`, one per server's primary, with a replication rule on the network access page, and a coordinated restore point (`SELECT * FROM kingres.create_restore_point('name')` on the map group primary) so that a restore of every server gives a state with no half-committed transaction. Run it from a Job or pod of your own with the same image (`kingres/kingres:0.4.0-pg18`), reaching a server by its pod name `kdb-0.kingres-hl.db.svc`, 5432, with the network policy and the rule allowing it, writing to a volume that is **not** the server's data volume **[not run]**. The pod has a read-only root file system, so do not `kubectl exec` a basebackup onto `/tmp` (1 GiB, in memory limits) or the data volume.
- **Logical:** `kingres-pg_dump` of a database from a pod of your own, as in the operator guide.
- Back up **outside the cluster** and separately from the data: `pki/ca.key` and `pki/revoked.json` of the manager leader, the ledger signing keys, the Secrets of the namespace (`<prefix>-operator`, `<prefix>-formation`, `<name>-rest-ca`), and the ConfigMap `<name>-formation-record` (it is how a new resource adopts an old cluster).

### 6.7 Metrics, alerts and logs

- **Metrics.** Each server serves `/metrics` (Prometheus text) on 8091 over HTTPS. It answers 401 without a token, and accepts a bearer token that is the metrics token (`KINGRES_METRICS_TOKEN`) or the session token of a role with `kingres_stats` or better. Chart path: set `metrics.serviceMonitor.enabled: true` (needs the Prometheus Operator CRDs) and make the Secret `<prefix>-metrics` with the key `token` (the chart's own Secret only exists with `auth.generate`): `kubectl -n db create secret generic prod-metrics --from-literal=token="$(openssl rand -hex 24)"`. The ServiceMonitor scrapes the console Service with that token and verifies the certificate against `ca.crt` with the server name `<name>-console.<ns>.svc`. Operator path: the resource has **no metrics token** in 0.3.x; scrape with the session token of a `kingres_stats` role, or add the setting some other way. The **operator's own** metrics are on port 8080 and its health on 8081, plain HTTP and without authentication: restrict them with a NetworkPolicy ([kubernetes.md](kubernetes.md) has one).
- **Alerts and health.** The console Dashboard and Alerts pages, `kingres-cli alert list`, and in operator mode `status.alerts.critical` and `.warning` (counts from at most 5000 open alerts). A cluster with a critical alert is never `Ready`.
- **Logs.** `kubectl -n db logs kdb-0 -c kingresd` (and `-c seed-setup-token` for the init container; add `--previous` after a restart). The console's Logs page shows the logs of every server. The operator: `kubectl -n kingres-system logs deploy/kingres-operator`; the chart Job: `kubectl -n db logs job/kdb-formation`. Events: `kubectl -n db get events --sort-by=.lastTimestamp`. The operator writes an event for each change it makes.

### 6.8 Rotating the operator's password

Raise the counter: `kubectl -n db patch kingresclusters.db.kingresdb.com prod --type=merge -p '{"spec":{"auth":{"rotateOperatorPassword":1}}}'`. The new password is written to `<prefix>-operator` (keys `next`, then `password`, with `previous` kept until every live server accepted the new one). Do not edit that Secret by hand.

---

## 7. Upgrade: manual into 0.4.0, by the operator from 0.4.0

**From 0.4.0 the operator upgrades a cluster of images** (release 0.4.0 to a later release, same PostgreSQL major): you change `spec.version` and `spec.image.digest`, approve the staged revision in `spec.update.approve`, and the operator starts an image run of `kingresd`, which keeps the order of the servers, the preflight and the extension updates. The steps, the approval fields, the image check (`spec.update.imageCheck: Pod`), the refusals and what to do when it stops are in "Upgrade by the operator" in [kubernetes.md](kubernetes.md). The rest of this section is the **manual procedure**, which is still the way into 0.4.0, the way for a cluster that has no image run, and **the way from 0.5.6 to 0.6.0**: a release with new migrations of the system database is refused by the preflight of the image run (check P4; see "From 0.5.6 to 0.6.0" in [upgrade.md](upgrade.md)).

**There is no console upgrade and no operator upgrade of a cluster of pods in 0.3.x.** The Upgrade page of the console (phase 19) does not offer a cluster of pods, and the operator reports the condition `UpgradeUnsupported` and changes nothing. The step from 0.3.x into 0.4.0 is this manual procedure (run on kind on PostgreSQL 18 and 19 on 2026-12-10), because the image run is a task of the running `kingresd` and a 0.3.x cluster has none. From 0.4.0 the operator upgrades a cluster by an image run: see "Upgrade by the operator" in [kubernetes.md](kubernetes.md). You replace the image and restart the pods yourself, one at a time, for the manual step. There is **no rollback**; the backup is the way back.

### 7.1 Before you start

1. Read the `[x.y.z]` section of the [CHANGELOG](../../CHANGELOG.md) and [upgrade.md](upgrade.md) for the target. Go from one version to the next of **the same PostgreSQL major**.
2. Make a backup ([6.6](#66-backups-physical-and-logical-by-hand)) and note the manager leader's server.
3. Put the new image on the nodes that host servers (pull it, or let `imagePullPolicy` do it): a slow pull in the middle of the procedure leaves a pod down.
4. Check the cluster is healthy: every pod `Ready`, `kingres-cli cluster status`, no critical alert, every server live, every standby streaming. Do not start with a failover running.
5. Do not edit the `KingresCluster` (or run `helm upgrade`) while pods differ: the operator rewrites the StatefulSet from the resource, and while the running version differs from `spec.version` it keeps the version it last wrote into the template, which would put the old image back.

While pods differ the cluster is **mixed**: distributed scans fail until the extensions are updated, no server is added or removed, and there is no switchover. Keep the time short.

### 7.2 The procedure

```sh
NS=db; NAME=kdb; NEW=kingres/kingres:0.6.1-pg18        # the new image, same major

# 1. Change the image of the StatefulSet. OnDelete: nothing restarts.
kubectl -n $NS set image sts/$NAME kingresd=$NEW

# 2. Delete the pods one at a time, the manager leader's server LAST.
#    After each one wait until the pod is Ready on the new image, every server is live,
#    and every standby streams with a small lag. Do not delete the next one before.
kubectl -n $NS delete pod $NAME-2 --wait=true
kubectl -n $NS wait --for=condition=Ready pod/$NAME-2 --timeout=10m
kingres-cli server list ; kingres-cli cluster topology        # all live, standbys in sync
kubectl -n $NS get pod $NAME-2 -o jsonpath='{.spec.containers[?(@.name=="kingresd")].image}{"\n"}'
# ... repeat for the other pods, the leader's last
```

Find the manager leader with the Servers page (a mark on one server) or `GET /api/v1/servers` (`isManagerLeader`): `kingres-cli --json server list` (checked). After each pod, the test script waits up to ten minutes for health. A pod comes back in 8 to 15 seconds when nothing is wrong. While a pod is down, the groups that its server leads are unavailable for writes unless automatic failover moves them; to avoid that, switch the server's groups over first with `kingres-cli server failover SERVER --mode graceful` **[not run]**.

3. **When every pod runs the new image**, update the extensions as in [upgrade.md](upgrade.md): `ALTER EXTENSION ... UPDATE` in every database, on every primary instance of every server (only if the release changed an extension; the CHANGELOG says; 0.3.0 changed none).
4. **Check** that the alert `versionMismatch` is gone and every server is live.
5. **Operator path only: bring the resource up to date**, last, once every pod runs the new image and `status.version` shows it: `kubectl -n db patch kingresclusters.db.kingresdb.com prod --type=merge -p '{"spec":{"version":"0.6.1"}}'` (and `spec.image.digest` if you pin one). The pod template already carries the new image, so nothing restarts (checked on kind with the release candidate of 0.4.0, three servers, 0.3.1 to 0.4.0, by `test-upgrade.sh`: while `spec.version` still said 0.3.1 the condition `Blocked` showed `UnsupportedVersion`, because the servers already reported 0.4.0; after the patch the cluster was `Ready` and no pod restarted). The condition `RestartRequired` with the reason `OlderTemplate` can stay after this: the pods carry the hash of an older revision of the StatefulSet template than the current one, although they run the new image. It is harmless and it clears when every pod has been restarted once more (one more pass of step 2: nothing changes but the label). For a **chart cluster**, run `helm upgrade` with the chart of the new tag and the same values (and a `formation.image.tag` that you have, see 7.3): the pod template it renders then equals what you set by hand, so nothing restarts.

This is exactly what [`kingres/deploy/test/upgrade/test-upgrade.sh`](../../deploy/test/upgrade/test-upgrade.sh) does (steps 1 to 4, on a cluster of three or more servers; `run-kind.sh OLD NEW OPERATOR_IMAGE` builds a kind cluster, forms an operator cluster on the old image and runs it). You can read it as the exact commands, or run it against a test cluster first. In the test record, from 0.2.1 images every step passed on both majors; from 0.2.2 images every step passed except that the alert `versionMismatch` stayed raised, which was a setup artefact (the new image reported an older version than the old one).

### 7.3 From 0.3.0 to 0.3.1

0.3.1 was published on 2026-12-07. This section was written from the branch of the release and run on kind before it; the first run of it on your cluster is yours to check. Read the `[0.3.1]` section of the CHANGELOG and "From 0.3.0 to 0.3.1" in [upgrade.md](upgrade.md) first.

- **Every instance restarts, on every server.** 0.3.1 adds a library, `kingres_ldap_password`, to the fixed preload list of every instance (it makes the stored LDAP bind password of search and bind available; it was held out of 0.3.0). A library on the preload list is loaded when an instance starts. On a machine that means restarting the instances yourself, standbys before primaries. **On Kubernetes the restart of a pod restarts all of its instances**, so the procedure of 7.2 is enough: each pod comes back with the new image, `kingresd` renders the new preload list into its instances and starts them with it. You do not control the order of primaries and standbys inside a pod; the order is the order of the pods. (This is read from the design note of the release, not run on a cluster.)
- **The console upgrade would refuse it anyway** (the preflight refuses a release that changes the preload list), and it is not available on Kubernetes.
- **No data migration.** The secret store of 0.3.0 was never written, the format is unchanged and the REST contract is unchanged.
- **Storing an LDAP bind password needs every server on 0.3.1** (the stage reaches every server and refuses if one is behind). Nothing is turned on by the upgrade.
- **Images.** The server image is `kingres/kingres:0.3.1-pgNN`. The chart of the 0.3.1 tree defaults to the operator image `kingres/operator:0.3.1`, which is published with the release like the server image; to keep the 0.3.0 operator image while you upgrade the servers, set `formation.image.tag=0.3.0` (chart path) or keep the operator you have (operator path; the operator is a separate Deployment, upgrade it by `helm upgrade` of its chart whenever you like: it is not on the data path, and a stopped operator does not stop the cluster).
- **What 0.3.1 changes on Kubernetes** (the operator chart carries these, so they arrive with `helm upgrade` of the operator chart, or of the cluster chart for a chart cluster): the **REST** certificate gets the names of the `-client` Service (the operator reissues it at its next pass; checked on kind: after `helm upgrade` of the operator chart to the 0.3.1 operator the Secret `<name>-rest-tls` of a cluster that 0.3.0 had made got a new serial with `kdb-client`, `kdb-client.db` and `kdb-client.db.svc` within 20 seconds, it verified against `<name>-ca`, no pod restarted, and the pods served the new certificate after about 100 seconds (the kubelet's volume update; no restart); for a cert-manager certificate the Certificate object changes and cert-manager reissues it (**[not run]**); the PostgreSQL certificate is the cluster CA's and does not change, see [5.3](#53-applications)); the operator no longer deletes the first-administrator Secret it made (and its Role no longer has `delete` on Secrets); and `initial.networkRules` is accepted, for a cluster that is made after the upgrade (a formed cluster keeps its rules, [5.3](#53-applications)). The CRD is a template of the operator chart, so `helm upgrade` replaces it; the new CRD accepts `initial.networkRules` and has no other change of shape.
- **Order for a chart cluster:** do 7.2 with `kubectl set image`, then `helm upgrade kdb <chart of the 0.3.1 tree> -n db -f values.yaml --set formation.image.tag=0.3.0`. The post-upgrade formation Job finds the record `Complete` and the cluster formed and changes nothing.

---

## 8. Remove a cluster, keep or lose the data

**Operator path.** Delete the `KingresCluster` **first**, wait until it is gone, and only then the namespace:

```sh
kubectl -n db delete kingresclusters.db.kingresdb.com prod        # the finalizer removes what the operator made
kubectl -n db get pods                                            # wait until the pods are gone
```

The finalizer removes the StatefulSet (its pods go with it), the Services, the budget, the network policy, the service account, the Ingress and a cert-manager Certificate. It **never** deletes a volume claim, a Secret, the ConfigMap `<name>-ca` or the formation record: a new resource of the same name over them adopts the cluster, with the data. To discard the data too:

```sh
kubectl -n db delete pvc -l app.kubernetes.io/name=kingres,app.kubernetes.io/instance=prod
kubectl -n db delete secret prod-admin-bootstrap prod-operator prod-formation prod-rest-tls prod-rest-ca    # the ones that exist
kubectl -n db delete configmap prod-ca prod-formation-record
kubectl delete namespace db
```

**If you deleted the namespace first** the operator's Role went with it, so the resource stays `Terminating` with the finalizer `db.kingresdb.com/cleanup`: remove the finalizer by hand (claims and Secrets are never touched by it): `kubectl -n db patch kingresclusters.db.kingresdb.com prod --type=merge -p '{"metadata":{"finalizers":[]}}'`. The event `CleanupForbidden` says the same when a delete is forbidden.

**Chart path.** `helm uninstall kdb -n db` removes the StatefulSet and the objects of the chart, and **leaves the claims, the Secrets and an Ingress hook**. Installing again with the same name in the same namespace adopts the cluster (the formation record says it is complete, and the Job does nothing). Delete the claims, Secrets and any console Ingress with `kubectl` when the data is not wanted. If the record says `Complete` and the pods are empty (new volumes), the Job stops with `FormationRecordedButPodsEmpty` and sends nothing; delete the record `<release>-formation-record` only if you want a new cluster in those pods.

**Removing the operator.** `helm uninstall kop -n kingres-system` removes the Deployment and its Roles. The CRD is **kept** (`helm.sh/resource-policy: keep`), so the resources and the clusters survive; delete the CRD yourself, and only after every `KingresCluster` is gone, because deleting the CRD deletes them. A running cluster keeps serving without the operator.

---

## 9. When something is wrong

First look: `kubectl -n db get pods,pvc,job`, then `kubectl -n db describe kingresclusters.db.kingresdb.com NAME` (operator path), `kubectl -n db get events --sort-by=.lastTimestamp`, then the logs of the pod, the Job or the operator.

| Symptom | Likely cause | What to do |
|---|---|---|
| Pods `Pending` | The claim is not bound (no default storage class, wrong `storage.className`, a zone mismatch); `antiAffinity: required` with fewer nodes than servers; the memory request does not fit | `kubectl -n db describe pod kdb-0` (Events), `kubectl -n db get pvc`; set `preferred` for a trial or add nodes |
| `ImagePullBackOff` on the operator or the formation Job | The nodes cannot pull `kingres/operator:<version>` (no access to Docker Hub, a mistyped tag, or a mistyped version), or `kingres/operator:0.3.0` was asked for before it was published | `docker pull kingres/operator:<version>` on a machine that can, then load or push it ([2.3](#23-the-images)); set `image.repository` / `formation.image.repository` |
| Pods `Running 1/1` but the cluster never forms (chart path) | The formation Job has not run or is failing; the pods are uninitialised | `kubectl -n db get job`; `kubectl -n db logs job/kdb-formation`; `helm upgrade` with the same values runs it again; a Job that exceeds `backoffLimit` is `Failed` and the release `failed`, nothing is lost |
| Phase `Forming` for long (operator) | The pods are not Ready, or the REST certificate or a Secret is missing | `describe` the resource: condition `Formed` says `Waiting` or `Retrying` with the reason; look at pod logs |
| `Blocked` `SecretMissing` | `<prefix>-operator` or `<prefix>-formation` was deleted after the formation (never made again) | Put them back: the password of `k8s_operator` (key `password`), or the formation key; the message says how |
| `Blocked` `SecretNotReadable` | A Secret outside the operator's name list (`secretPrefix`, `tls.secretName`) | Add it to `managedClusters[]` (`secretPrefix`, `tlsSecretName`) and `helm upgrade` the operator chart |
| `Blocked` `NamespaceInUse` | A second `KingresCluster` in the namespace | One cluster per namespace; delete the younger one (it owns nothing) |
| `Blocked` `NameTooLong` / `InvalidSpec` | The server id would exceed 63 characters, or a field is wrong | The message lists every problem; a cluster cannot be renamed |
| `Blocked` `PinMismatch` | The certificate pin read from the pod's log and over REST differ; nothing was sent to the new server | Wait: a server that is re-added shows the old cluster's certificate for 10 to 20 s; if it stays, look at the pod's log |
| `Blocked` `ServerLost` | A server is in the catalog but its pod is uninitialised (its volume was replaced) | Remove the dead server from the cluster ([below](#a-pods-volume-was-lost)), then the operator joins it again |
| `Blocked` `FormationRecordedButPodsEmpty` | The record says formed, the pods are empty (every volume replaced) | Restore the volumes; delete `<name>-formation-record` **only** if you want a new, empty cluster |
| `Blocked` `ClusterIdentityConflict` | The pods report different clusters or a standalone node | Nothing was changed; find the pod that does not belong (old volume from another cluster) |
| `Blocked` `ObjectNotManaged` | An object of that name exists and is not the operator's (for example a chart-made one) | The operator never takes over what is not its own; remove or rename the other object |
| `Blocked` `ScaleBlocked` / `DrainStalled` | The drain is refused (a rebalance runs, the server holds the map group with no standby elsewhere) or waits too long | `kubectl describe` shows the reason; see [operator-guide.md](operator-guide.md) section 3 for the refusals; set `spec.servers` back to the running count to cancel |
| `Degraded`, a server `dead` | Pod down, node lost, or the instance cannot start | `kubectl get pods -o wide`; a pod `Terminating` on a lost node: taint the node `out-of-service` or delete it ([6.4](#64-failover-in-kubernetes)); `kubectl logs POD -c kingresd` |
| `PdbOverrideNeeded` | The cluster has been unhealthy for 15 minutes and the budget went back to 1 | A drain is allowed again although a server is down; decide by hand or delete the budget |
| `CaKeyNotEscrowed` | The escrow is on but not complete (no ready standby of the map group yet) | Wait for a standby; check `getCaEscrow`; with the escrow off, copy the key ([4.5](#45-the-ca-keys)) |
| `UpgradeUnsupported` | You changed `spec.version`; the operator of 0.3.x does not upgrade, and a cluster that runs 0.3.x has no image run (the reason `NoImageRun`) | Use [section 7](#7-upgrade-manual-into-040-by-the-operator-from-040); it is a statement, not an error |
| Pod `Running` but never `Ready` | `/readyz` answers 503: the server's own primary has failed over to another server, or it is still resuming (the startup probe waits up to 300 s) | `kubectl logs POD -c kingresd`; `kingres-cli server list`; wait, or see the failover state |
| `CrashLoopBackOff`, `permission denied` on `/var/lib/kingres` | The storage class ignores `fsGroup` | Use a class that honours `fsGroup`, or an init step of your own that sets ownership to 10001 (not provided) |
| Pod killed (`OOMKilled`) | The memory limit is too low for the worst case | Raise `resources.memory` (and restart the pods one by one); each OOM is a hard stop of every instance in the pod |
| Console works but 401 or 429 after a few sign-ins behind an Ingress | The trusted proxy ranges do not name the controller pods | Set `trustedProxyRanges` to the network of the controller pods (not wider than /8); with the policy on set `controllerSelector` |
| Applications cannot connect (timeout) | The NetworkPolicy does not list them | `networkPolicy.clientSelectors` ([5.3](#53-applications)) |
| Applications connect and are refused (`no pg_hba.conf entry`) | The network access rules admit loopback only | Add a rule for the pod network: `initial.networkRules` at the creation (0.3.1) or the console afterwards ([5.3](#53-applications)) |
| `x509` / `SSL error: certificate verify failed` or `does not match host name "kdb-client..."` | PostgreSQL serves a certificate of the cluster's own CA with the pod names only (0.3.0 and 0.3.1; from 0.4.0 it also names `kdb-client`, after the certificate is next issued or renewed) | Use the cluster CA (`pki/ca.crt` of a pod) with `verify-ca` or `verify-full`; in 0.3.x `verify-full` only against a pod name, not against `kdb-client` ([5.3](#53-applications)) |
| `kubectl -n db delete` of the resource hangs in `Terminating` | The namespace was deleted first | Remove the finalizer ([section 8](#8-remove-a-cluster-keep-or-lose-the-data)) |
| Operator pod down or crashing | Image missing, RBAC missing for a namespace not in `managedClusters` | `kubectl -n kingres-system describe deploy/kingres-operator`, `logs`; **the clusters keep serving and failing over**; changes (scale, status, drift) wait; restart or fix it and it catches up (a Lease decides which replica leads) |
| Operator "cache never synced" for a namespace | The namespace is not in `managedClusters` (no Role there) | Add it and `helm upgrade` |

### A pod's volume was lost

A pod whose claim was deleted or replaced starts **empty**: the init container writes its setup token, and `kingresd` comes up uninitialised while the catalog still lists the server. The cluster shows that server `dead` and `ServerLost`. **[not run]**

1. Check the cluster is otherwise healthy and the server's groups are served by their standbys (fail them over if automatic failover is off: `kingres-cli server failover kdb-2.kingres-hl.db.svc --mode hard`).
2. Remove the dead server from the cluster: `kingres-cli server remove kdb-2.kingres-hl.db.svc` (refused with 422 `node_state_invalid` until the server has been failed over).
3. Operator path: the operator joins the empty pod again by itself; its standby groups are rebuilt. Chart path: `helm upgrade` with the same values runs the formation Job, which joins it. Then run a rebalance to give the server data back.

If **every** claim was lost, you have no cluster: restore from your backup ([6.6](#66-backups-physical-and-logical-by-hand)). Do not delete `<name>-formation-record` until you know you want a new cluster.

### The operator is down

The cluster does not depend on it: servers serve, replicate and fail over under `kingresd`. What stops: scale-up and scale-down, reconciling of objects, the status, the budget toggle, the rotation of the password. `kubectl -n kingres-system get deploy,pods`; `kubectl -n kingres-system logs deploy/kingres-operator`. When it is back it reads the Lease and the resources and carries on; a scale-down in progress is repeatable (the step is in the status, and no drain or removal is done twice).

---

## 10. Field reference

Generated from `values.yaml` and the CRD of the tag. "Default" `-` means no default: the value is required or optional with no effect when absent.

### 10.1 The cluster chart `kingres-cluster`

Chart `version` and `appVersion` equal the KingresDB version (0.6.1). `kubeVersion: ">=1.35.0-0"`. The values file is checked by `values.schema.json`.

| Value | Type | Default | Meaning |
|---|---|---|---|
| `postgresMajor` | int, 18 or 19 | **required** | PostgreSQL major; picks the image tag `<appVersion>-pg<major>`; cannot change |
| `servers` | int | 3 | Number of pods (servers). 1 is a trial; 2 needs `acceptTwoServers` |
| `acceptTwoServers` | bool | false | Allows `servers: 2` |
| `resources.memory` | string (Mi, Gi, Ti) | **required** | Container memory limit and request; the quota is derived from it |
| `resources.cpu` | string | `"1"` | CPU request |
| `resources.cpuLimit` | string | `""` | CPU limit (none by default) |
| `storage.size` | string | **required** | Size of each server's claim |
| `storage.className` | string | `""` | StorageClass (cluster default when empty) |
| `storage.accessModes` | list | `[ReadWriteOnce]` | Access modes of the claims |
| `replication.standbysPerGroup` | int 0 to 8 | 1 | Standbys per group; applied once at the formation |
| `initial.clusterName` | string | `""` (release name) | Cluster name; once |
| `initial.durability` | `sync` or `async` | `sync` | Once |
| `initial.sharding` | bool | true | Once |
| `initial.ledger` | bool | true | Once |
| `initial.autoFailover` | bool | false | Automatic failover at the start; once |
| `initial.caKeyEscrow` | bool | true | Switch the CA key escrow on at the formation |
| `initial.networkRules` | list of `{source, description}` | `[]` | From 0.3.1: networks whose clients may open a TLS connection and sign in with a password (rule `hostssl all all <source> scram-sha-256`, after the default loopback rules); at most 16, each at least /8 (IPv4) or /32 (IPv6); applied once, at the creation. **Refused in 0.3.0** |
| `auth.existingSecret` | string | `""` | Prefix of the Secrets you made (`-admin-bootstrap`, `-operator`, `-formation`, `-metrics`); required unless `auth.generate` |
| `auth.generate` | bool | false | Make the Secrets (trial only; needs a live cluster) |
| `auth.adminUsername` | string | `root_admin` | First administrator (not `postgres`, not starting with `kingres` or `pg_`) |
| `tls.existingSecret` | string | `""` | `kubernetes.io/tls` Secret with `ca.crt`; one of this or `certManager` is required |
| `tls.certManager.enabled` | bool | false | Make a cert-manager Certificate `<release>-rest` |
| `tls.certManager.issuerRef` | object | `{}` | `{name, kind, group}` of the issuer |
| `tls.extraDnsNames` | list | `[]` | More names in the Certificate |
| `tls.caCert` | string (PEM) | `""` | Public CA, put into the ConfigMap `<release>-ca` |
| `image.repository` | string | `kingres/kingres` | Server image repository |
| `image.tag` | string | `""` (`<appVersion>-pg<major>`) | Must carry `-pg<major>` and not move |
| `image.digest` | string | `""` | Appended to the tag |
| `image.pullPolicy` | string | `IfNotPresent` | |
| `image.variant` | `plain` or `full` | `plain` | Image variant (`full` appends `-full`); immutable |
| `image.allowMutableTag` | bool | false | Allow a moving tag such as `latest-pg18` |
| `imagePullSecrets` | list | `[]` | For the server and the init container |
| `formation.image.repository` | string | `kingres/operator` | The operator image the Job runs (on Docker Hub: 0.3.0 and every release from 0.3.1) |
| `formation.image.tag` | string | `""` (`appVersion`) | |
| `formation.image.digest` | string | `""` | |
| `formation.image.pullPolicy` | string | `IfNotPresent` | |
| `formation.backoffLimit` | int | 3 | Job retries |
| `formation.activeDeadlineSeconds` | int | 3600 | Job deadline |
| `formation.resources` | object | requests 50m / 64Mi, limit 256Mi memory | Of the Job |
| `scheduling.antiAffinity` | `preferred` or `required` | `preferred` | Pod anti-affinity by hostname |
| `scheduling.topologySpread` | bool | true | Zone spread, `ScheduleAnyway` |
| `nodeSelector` | map | `{}` | Added to `kubernetes.io/arch: amd64` (always set) |
| `tolerations` | list | `[]` | |
| `priorityClassName` | string | `""` | |
| `podSecurity.seccompProfile` | string | `RuntimeDefault` | The only pod-security knob |
| `podAnnotations`, `podLabels` | map | `{}` | |
| `service.client.type` | string | `ClusterIP` | Also `annotations`, `loadBalancerSourceRanges` |
| `service.console.type` | string | `ClusterIP` | Also `annotations`, `loadBalancerSourceRanges`; `externalTrafficPolicy` (default `Local`, for LoadBalancer and NodePort) |
| `ingress.console.enabled` | bool | false | Console Ingress, a hook after the formation |
| `ingress.console.className`, `.host` | string | `""` | Required when enabled |
| `ingress.console.paths` | list | `[{path: /, pathType: Prefix}]` | |
| `ingress.console.tls.secretName` | string | `""` | Required when enabled |
| `ingress.console.preset` | `generic`, `nginx`, `traefik` | `generic` | `generic` enforces nothing |
| `ingress.console.verifyBackend` | bool | true | HTTPS to the pods with verification |
| `ingress.console.verifyBackendCaSecret` | string | `""` | Secret with `ca.crt` in the Ingress namespace (nginx) |
| `ingress.console.allowedSourceRanges` | list | `[]` | Required; enforced by the preset |
| `ingress.console.sourceRangesEnforcedExternally` | bool | false | Say you enforce them outside (needed for `generic`) |
| `ingress.console.trustedProxyRanges` | list | `[]` | Required; becomes `KINGRES_TRUSTED_PROXIES`; at most /8 (IPv4), /32 (IPv6) |
| `ingress.console.acknowledgeNoPolicy` | bool | false | Allow `trustedProxyRanges` with the policy off |
| `ingress.console.controllerSelector` | object | `{}` | `{namespaceSelector, podSelector}` of the controller pods |
| `ingress.console.annotations` | map | `{}` | Added, never override the preset; snippets and security annotations refused |
| `ingress.console.traefik.serversTransport` | string | `""` | `<namespace>-<name>@kubernetescrd`, with `verifyBackend` |
| `clientEntryPoint.enabled` | bool | false | Off; changes what address rules mean |
| `networkPolicy.enabled` | bool | true | |
| `networkPolicy.consoleSelectors` | list | `[]` | Peers for 8091 |
| `networkPolicy.clientSelectors` | list | `[]` | Peers for 5432 |
| `networkPolicy.operatorSelector` | object | pods `app.kubernetes.io/name=kingres-operator` | Set `namespaceSelector` if the operator runs elsewhere |
| `networkPolicy.egress` | list | `[]` | Optional egress rules (none by default) |
| `terminationGracePeriodSeconds` | int | 180 | Not below 150 |
| `shm.sizeLimit` | string | `""` | `/dev/shm` (default the smaller of 1 GiB and memory/8) |
| `tmp.sizeLimit` | string | `1Gi` | `/tmp` |
| `metrics.serviceMonitor.enabled` | bool | false | Needs the Prometheus Operator CRDs and the Secret `<prefix>-metrics` |
| `extraEnv` | list | `[]` | `{name, value}` of `KINGRES_*` settings the chart does not own |

### 10.2 The `KingresCluster` resource

`apiVersion: db.kingresdb.com/v1alpha1`, `kind: KingresCluster`, namespaced, plural `kingresclusters`, no short name, status subresource, columns Servers, Version, Phase, Age. `*` marks required fields.

| Field | Type | Default | Meaning |
|---|---|---|---|
| `spec.servers` * | int 1 to 99 | 3 | Pods (servers); 2 needs `acceptTwoServers`; may drop by only one at a time |
| `spec.acceptTwoServers` | bool | false | |
| `spec.postgresMajor` * | 18 or 19 | none | Immutable |
| `spec.version` * | string `x.y.z` | none | KingresDB version; the image is `<repository>:<version>-pg<major>` |
| `spec.image.repository` | string | `kingres/kingres` | |
| `spec.image.variant` | `plain`, `full` | `plain` | Immutable |
| `spec.image.digest` | `sha256:...` | `""` | |
| `spec.image.pullPolicy` | `Always`, `IfNotPresent`, `Never` | `IfNotPresent` | |
| `spec.image.pullSecrets` | list of names | | Secrets of the namespace |
| `spec.resources.memory` * | string (Mi, Gi, Ti, at most 12 chars) | none | Container limit and request; at least 1 GiB x (1 + standbys) |
| `spec.resources.cpu` | string | `"1"` | Request |
| `spec.resources.cpuLimit` | string | none | |
| `spec.storage.size` * | string | none | Per server; cannot be lowered |
| `spec.storage.className` | string | none | |
| `spec.storage.accessModes` | list | `[ReadWriteOnce]` | |
| `spec.replication.standbysPerGroup` | int 0 to 8 | 1 | Once |
| `spec.initial.clusterName` | string | resource name | Once |
| `spec.initial.durability` | `sync`, `async` | `sync` | Once |
| `spec.initial.sharding`, `.ledger` | bool | true, true | Once |
| `spec.initial.autoFailover` | bool | false | Once |
| `spec.initial.caKeyEscrow` | bool | true | Once |
| `spec.initial.networkRules` | list `{source, description}` (max 16) | none | From 0.3.1: as `initial.networkRules` of the chart; **refused by the 0.3.0 operator** (a 0.3.0 CRD says "not supported yet"; upgrade the operator chart, which carries the CRD) |
| `spec.auth.secretPrefix` | string | resource name | Prefix of the Secrets; must match `managedClusters[].secretPrefix` |
| `spec.auth.rotateOperatorPassword` | int >= 0 | 0 | Raise it to rotate the operator's password |
| `spec.tls.mode` | `operator`, `certManager`, `secret` | `operator` | |
| `spec.tls.secretName` | string | | Mode `secret` |
| `spec.tls.issuerRef` | `{name*, kind, group}` | | Mode `certManager` |
| `spec.tls.extraDnsNames` | list | | |
| `spec.scheduling.antiAffinity` | `preferred`, `required` | `preferred` | |
| `spec.scheduling.topologySpread` | bool | true | |
| `spec.scheduling.nodeSelector` | map | | Added to `kubernetes.io/arch: amd64` |
| `spec.scheduling.priorityClassName` | string | | |
| `spec.services.client.type` | `ClusterIP`, `NodePort`, `LoadBalancer` | `ClusterIP` | And `loadBalancerSourceRanges` |
| `spec.services.console.type` | same | `ClusterIP` | And `loadBalancerSourceRanges` |
| `spec.services.console.ingress.*` | | off | `enabled`, `className`, `host`, `paths[]` (`path`, `pathType` Prefix/Exact), `tlsSecretName`, `preset` (`generic`, `nginx`, `traefik`), `verifyBackend` (true), `sourceRangesEnforcedExternally`, `allowedSourceRanges` (max 64), `trustedProxyRanges` (max 16, /8 to /32 rule), `annotations` (max 32, restricted); needs `ingress.enabled` on the operator chart |
| `spec.networkPolicy.enabled` | bool | true | |
| `spec.networkPolicy.clientSelectors`, `.consoleSelectors` | list of `{namespaceSelector, podSelector}` (max 32) | | Peers for 5432, for 8091 |
| `spec.networkPolicy.operatorSelector` | `{namespaceSelector, podSelector}` | the operator's pods | |
| `spec.update.imageCheck` | `Manual`, `Pod` | `Manual` | For the update run of 0.4.0: `Pod` makes one short-lived pod per node that hosts a server and checks the approved digest before the run starts (needs `imageCheck.enabled=true` on the operator chart) |
| `spec.update.approve.*` | | | `revision`, `imageDigest`, `backupConfirmed`, `acceptedOutages`, `acceptVisibilityGap`, `typedVersion`: the approval of a staged revision for the update run of 0.4.0 (unused by the operator of 0.3.x); each revision is approved on its own |

Status (read only): `phase` (`Forming`, `Ready`, `Degraded`, `Updating`, `Scaling`, `Blocked`), `clusterId`, `version`, `formation.phase`, `servers[]` (`name`, `serverId`, `pod`, `state`, `version`, `managerLeader`), `scale`, `update`, `orphanedVolumes`, `certificateExpiresAt`, `autoFailover.enabled`, `alerts.critical`/`warning`, `operatorPasswordRotation`, `conditions[]`. Condition types: `Available`, `Formed`, `Healthy`, `Progressing`, `RestartRequired`, `UpdatePending`, `Blocked`, `CaKeyNotEscrowed`, `PdbOverrideNeeded`, `CertificateExpiring`, `AutoFailoverOff`, `UpgradeUnsupported`, `DrainWaiting`, `ConsoleBlocked`, `CertificateBlocked`.

What the resource does **not** have, and the chart does: `extraEnv`, `tolerations`, `podAnnotations`, `podLabels`, `imagePullSecrets` (here `image.pullSecrets`), `shm`, `tmp`, `terminationGracePeriodSeconds`, `metrics`, `clientEntryPoint`.

### 10.3 The operator chart `kingres-operator`

| Value | Type | Default | Meaning |
|---|---|---|---|
| `managedClusters` | list | **required** | `{name, namespace (default the release's), secretPrefix (default name), tlsSecretName}` of each cluster the operator may manage |
| `image.repository` | string | `kingres/operator` | On Docker Hub: 0.3.0 and every release from 0.3.1 |
| `image.tag`, `.digest`, `.pullPolicy` | string | `""` (`appVersion`), `""`, `IfNotPresent` | |
| `imagePullSecrets` | list | `[]` | |
| `replicas` | int | 1 | A second replica only stands by (leader election) |
| `crds.install` | bool | true | Install the CRD as a template (kept on uninstall) |
| `ingress.enabled` | bool | false | Give the operator the verbs for Ingresses (it can then publish any Service of its namespaces) |
| `certManager.enabled` | bool | false | Verbs for Certificates (`tls.mode: certManager`) |
| `admissionPolicy.enabled` | bool | false | The optional ValidatingAdmissionPolicy (needs rights to make cluster-scoped objects) |
| `resources` | object | requests 50m / 64Mi, limit 256Mi | |
| `podAnnotations`, `nodeSelector`, `tolerations`, `priorityClassName` | | empty | |

The Deployment runs `manager --leader-elect=true --leader-election-namespace=<release namespace> --operator-namespace=<release namespace> --watch-namespaces=<the namespaces of managedClusters>`, with metrics on :8080 and probes on :8081.

---

## 11. Known limits on Kubernetes

- **The charts are not in a chart repository:** install them from the source tree of the tag, or from the OCI artifacts on GitHub Packages (from 0.3.1: `oci://ghcr.io/kingresdb/charts/kingres-cluster` and `.../kingres-operator`). (The operator image is on Docker Hub and GitHub Packages: `kingres/operator:0.3.0` and every release from 0.3.1.)
- **The step into 0.4.0 is manual.** The operator of 0.3.x reports `UpgradeUnsupported` and a cluster that runs 0.3.x has no image run; from 0.4.0 the operator upgrades by an image run, and the console upgrade still does not offer a cluster of pods. There is no rollback.
- **Backup and restore have not been run on Kubernetes.** A restore of a cluster works on plain Docker servers with a restart policy, but it has not been run on pods; a snapshot of the volumes is not a backup of a cluster of several groups.
- **The chart alone does not drain on scale-down, and does not restart pods** after a template change; you do both by hand (the operator drains, and restarts nothing either).
- **Not proved on a cluster:** storage classes other than the local provisioner, managed Kubernetes services, an ARM image (there is none), Pod Security with the chart on PostgreSQL 19. The node drain (6.5) ran on kind on 2026-12-06.
- **One cluster per namespace**; a cluster cannot be renamed; the PostgreSQL major cannot change; `initial.*` and `replication` are applied once.
- **`initial.networkRules` needs 0.3.1.** On 0.3.0 it is refused: set the network access in the console after the formation, and until you do only loopback can log in with a password. Every cluster that 0.3.0 formed keeps its rules even after the upgrade (the list is applied only when a cluster is made).
- **One REST certificate for the whole cluster**; one volume per server (no separate WAL volume; the Warm-up WAL move is not wired to Kubernetes volumes); no volume expansion by the operator; no OpenShift restricted user numbers (the image runs as 10001); IPv6-only clusters; no Gateway API route for the console; no service-mesh sidecar (the pods say `sidecar.istio.io/inject: "false"`); no autoscaler on the StatefulSet.
- **The resource has fewer knobs than the chart:** no `extraEnv`, `tolerations`, metrics token, `shm`/`tmp` sizes.
- **The operator finds drift by a hash of what it wants**, not by comparing the live object: a manual edit of an object it made is not undone until the resource changes. Do not edit its objects by hand; change the resource.
- **The operator's rights** inside its namespace stay wide where Kubernetes cannot narrow them (create of StatefulSets, accounts and Secrets, `pods/log`); the optional admission policy narrows them. Its metrics and health ports are plain HTTP without authentication and its pod has no NetworkPolicy; the guide [kubernetes.md](kubernetes.md) gives one to add.
- **The previous operator password** is dropped only when every server is live; a server dead for good keeps the key until it is removed.
- **A lost node needs your decision** (the out-of-service taint); neither the chart nor the operator force-deletes a pod.
- The database limits of KingresDB itself (for example `SERIALIZABLE` across shard groups) are in [limitations.md](limitations.md).
