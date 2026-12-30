<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# kingres-operator: the operator of KingresDB on Kubernetes

**Step-by-step guide: [docs/guide/kubernetes-howto.md](../../../docs/guide/kubernetes-howto.md).** **The image `kingres/operator:<version>` (`image.repository`) is on Docker Hub and on GitHub Packages (`ghcr.io/kingresdb/operator`): `0.3.0` (published after the release) and every release from 0.3.1 (with the release). It can also be built from the source tree of the tag (`bash kingres/operator/scripts/build-image.sh`).** The chart is installed from the source tree of the tag or, from 0.3.1, from the OCI artifact `oci://ghcr.io/kingresdb/charts/kingres-operator` on GitHub Packages; it is not published to a chart repository.

**Released in 0.3.0 (2026-12-05); version 0.3.1 (2026-12-07) has the fixes listed in the CHANGELOG; from version 0.4.0 (2026-12-12) the operator upgrades a cluster by an image run of `kingresd`; version 0.4.1 (2026-12-13), version 0.5.0 (2026-12-15), version 0.5.1 (2026-12-16), version 0.5.2 (2026-12-17), version 0.5.3 (2026-12-19), version 0.5.4 (2026-12-19), version 0.5.5 (2026-12-20), version 0.5.6 (2026-12-21), version 0.6.0 (2026-12-29) and version 0.6.1 (2026-12-31) have the fixes listed in the CHANGELOG.** Phase 21, design section 16 ([design](../../../docs/design/kubernetes-phase21.md)). It installs the `KingresCluster` CRD and the controller, which forms, scales, drains, rotates its own password and finalizes a cluster (see [kingres/operator/README.md](../../../operator/README.md); the update run by an image run of `kingresd` is built in 0.4.0, [ADR 0075](../../../docs/adr/0075-the-operator-upgrades-a-kubernetes-cluster-by-replacing-pods-in-the-order-of-an-image-run-of-kingresd.md)). It has run on kind 1.35 and 1.37 and on k3d with images built from the branch for PostgreSQL 18; the evidence and what is not proved (the pg19 packaging, storage classes, upgrades) are in `kingres/deploy/test/chart/CLUSTER-TEST-RECORD.md`.

The operator is optional. The chart `kingres-cluster` works without it, and a cluster that the chart made is never touched by an operator unless a person labels it (K13). The operator is not on the path of the data: with it stopped, a cluster serves and fails over as before.

## What it creates

| Object | Notes |
|---|---|
| CustomResourceDefinition `kingresclusters.db.kingresdb.com` | a template guarded by `crds.install` (Helm does not upgrade a `crds/` directory); generated from the types by `kingres/operator/scripts/generate.sh`, and a test checks that the chart carries exactly the generated file |
| ServiceAccount, Deployment `kingres-operator` | non-root (10001), read-only root file system, no capabilities, `RuntimeDefault` seccomp, leader election by a Lease, probes on `/healthz` and `/readyz` |
| Role and RoleBinding in each namespace of a managed cluster | namespaced only; there is no ClusterRole |

## Values you must give

```yaml
managedClusters:
  - name: prod            # the KingresCluster
    namespace: db         # default: the namespace of the release
    secretPrefix: prod    # default: the name
```

`managedClusters` is required. RBAC cannot limit a Secret by label, so the Role gives `get` and `update` on the Secrets of the listed clusters **by name** (no `delete`: from 0.3.1 the operator keeps the first-administrator Secret it made; 0.3.0 had `delete` on `<prefix>-admin-bootstrap`) (`<prefix>-admin-bootstrap`, `-operator`, `-formation`, `-metrics`, `<name>-rest-tls`, `<name>-rest-ca` (the CA key, which no pod mounts), `<name>-ca-bundle`), and `create` (which cannot be limited by name). A cluster that is not listed is not managed until you extend the list with `helm upgrade`. A namespace in which no cluster is listed gets no Secret rule at all, because an empty list of names would mean every Secret.

## What the Role grants, and what it does not

Granted: `kingresclusters` (and `/status`, `/finalizers`), StatefulSets (no delete), pods (get, list, watch, delete; and `pods/log` get), Services, ConfigMaps, PodDisruptionBudgets and NetworkPolicies, events, and the Lease. Ingress verbs only with `ingress.enabled`.

Not granted: any verb on volume claims beyond reading (the operator can never delete or change a claim, K4), `pods/exec`, `pods/create`, `list` or `watch` on Secrets, anything on nodes, and anything cluster-wide.

**What this really allows, said plainly (Th10):** an operator that may write StatefulSets, delete pods and read `pods/log` can run any pod in its namespace, mount any Secret of the namespace and read it back from a log. No RBAC rule narrows that. The namespace is the operator's trust boundary: use a namespace of its own for each cluster, and treat a person who can create a `KingresCluster` there as a person who can run pods there.

## Values

See [values.yaml](values.yaml) and [values.schema.json](values.schema.json).

## Admission policy (optional)

`admissionPolicy.enabled=true` renders a `ValidatingAdmissionPolicy` and its binding (CEL, no
webhook, no serving certificate). It applies only to StatefulSets written by the operator's
service account in the namespaces of the listed clusters, and refuses a pod that:

- has a volume other than secret, emptyDir, configMap, downwardAPI, projected or persistentVolumeClaim (no host path, csi, nfs);
- mounts a Secret, by a secret volume or a projected source, other than the `-rest-tls`, `-formation` and `tlsSecretName` Secrets of those clusters, or projects a service account token;
- reads a Secret by `secretKeyRef` or `envFrom` in any container, init container or ephemeral container;
- runs under a service account other than the one of a listed cluster;
- uses a host namespace, a host port, an added capability, or is privileged (init and ephemeral containers included).

It narrows a bug of the operator or a stolen token used straight against the API; it does not
defend against the operator's own code. What it leaves open: `imagePullSecrets` (the kubelet
uses them to pull, nothing is mounted), the image itself, and anything the API allows the pods'
service account (the pods of a cluster have no rights). The expressions are evaluated by a Go
test (cel-go) against the operator's real StatefulSet and against one object per rule. It is
cluster-scoped, so the person installing the chart needs the right to create such objects. Off by default.

## cert-manager (optional)

`certManager.enabled=true` gives the operator the verbs on `certificates.cert-manager.io`
that `tls.mode: certManager` of a `KingresCluster` needs: `get`, `list`, `watch` and
`create`, and `update`, `patch` and `delete` only on the Certificate `<cluster>-rest` of
each listed cluster. Without it a resource with that mode is `Blocked` and says so. The
issuer must give a `ca.crt` in the Secret, because the servers verify each other with it.

## Order of deletion

The Role of the operator lives in the namespace of each cluster. Delete the `KingresCluster` first and the namespace after it; a namespace deleted first leaves the resource in `Terminating` and the finalizer `db.kingresdb.com/cleanup` has to be removed by hand. See `kingres/operator/README.md`.

## Known limits

The operator finds drift by a hash of what it wants, not by comparing the live object (a manual edit of an object is not undone until the resource changes); its metrics and health ports are plain HTTP without authentication and its pod has no NetworkPolicy (the guide gives one to add); a replacement of its CA has no overlap; and its rights inside a namespace stay wide where Kubernetes cannot name them (the optional admission policy narrows them). See "Known limits of the first version" in [docs/guide/kubernetes.md](../../../docs/guide/kubernetes.md).

## The image check before an update (`imageCheck.enabled`)

A KingresCluster with `spec.update.imageCheck: Pod` makes the operator run one short-lived pod per node that hosts a server, with the approved image digest and the command `kingresd -version`, **before** an update is started: a node that cannot pull or run the image stops the update while nothing was touched (design `docs/design/kubernetes-upgrade-image-run.md`, section 14). It needs the verb `create` on `pods`, which nothing else in the operator needs, so the chart gives it only with `imageCheck.enabled=true` and then renders the `ValidatingAdmissionPolicy` `kingres-operator-image-check` with its binding. The policy lets the operator's service account create only a pod of one container of an image of `imageCheck.imageRepository` (default `kingres/kingres`) with a digest, pinned to a node, restart policy `Never`, no volume, no service account token, no environment, no host namespace and no privilege. It needs Kubernetes 1.30 or newer and the right to create cluster-scoped objects. Without `imageCheck.enabled`, a cluster with `imageCheck: Pod` reports `UpdateBlocked` with the reason `ImageCheckPolicyMissing` (the operator may not read the policy) and the update does not start; `imageCheck: Manual` (the default) needs none of this.

**Pull secrets, priority classes, webhooks.** The operator names the pull secrets on the check pod (the cluster's own, else those of the default service account), and the policy allows only `imageCheck.pullSecrets`: list every secret that your pods use to pull. A cluster with a `globalDefault` PriorityClass needs `imageCheck.allowedPriorityClasses` (the class) and `imageCheck.maxPriority` (at least its value). The pod has exactly the requests and limits of the operator's check pod, so a LimitRange that adds defaults, and a mutating webhook that adds labels, annotations, environment, volumes or containers to every pod, make the check fail closed: exclude the pods with the label `app.kubernetes.io/component: image-check` from the webhook.

The policy confines the check pod fully: one container with the command `/opt/kingres/bin/kingresd -version`, no volume, no service account token, no priority, no tolerations except the two of the API server, non-root, no privilege escalation, all capabilities dropped, cpu and memory limits, and an image `<repository>:<tag>@sha256:...`. The repositories are `imageCheck.imageRepository` (default `kingres/kingres`; set it to `""` to use only the list) and `imageCheck.imageRepositories`; an image matches when it starts with a repository and a colon, so `registry.example/team/kingres` allows `registry.example/team/kingres:0.4.0-pg18@sha256:...` and not `registry.example/team/kingres-x`. A private registry needs its repository in the list and, when `spec.image.pullSecrets` is used, the Secret names in `imageCheck.pullSecrets`. With `imageCheck.enabled` the chart also renders a ClusterRole and ClusterRoleBinding with `get` on the one binding `kingres-operator-image-check` (the operator reads it before it makes a pod, and makes none without it): the only cluster-scoped grant of the chart.
