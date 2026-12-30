<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# kingres-cluster: a KingresDB cluster on Kubernetes

**Step-by-step guide: [docs/guide/kubernetes-howto.md](../../../docs/guide/kubernetes-howto.md).** **The image `kingres/operator:<version>` that the formation Job runs (`formation.image`) is on Docker Hub and on GitHub Packages (`ghcr.io/kingresdb/operator`): `0.3.0` (published after the release) and every release from 0.3.1 (with the release). It can also be built from the source tree of the tag (`bash kingres/operator/scripts/build-image.sh`).** The chart is installed from the source tree of the tag or, from 0.3.1, from the OCI artifact `oci://ghcr.io/kingresdb/charts/kingres-cluster` on GitHub Packages; it is not published to a chart repository.

**Released in 0.3.0 (2026-12-05); version 0.3.1 (2026-12-07) adds `initial.networkRules` and the fixes listed in the CHANGELOG; version 0.4.0 (2026-12-12) is the release in which the operator upgrades a cluster; version 0.4.1 (2026-12-13), version 0.5.0 (2026-12-15), version 0.5.1 (2026-12-16), version 0.5.2 (2026-12-17), version 0.5.3 (2026-12-19), version 0.5.4 (2026-12-19), version 0.5.5 (2026-12-20), version 0.5.6 (2026-12-21), version 0.6.0 (2026-12-29) and version 0.6.1 (2026-12-31) have the fixes listed in the CHANGELOG.** Phase 21 of the roadmap. The design is [docs/design/kubernetes-phase21.md](../../../docs/design/kubernetes-phase21.md) and the decisions are in [ADR 0053](../../../docs/adr/0053-kingresdb-on-kubernetes-is-a-helm-chart-and-an-operator-that-leave-failover-to-kingresd.md). The chart is rendered, linted and schema-checked offline (`kingres/deploy/test/chart/`) and has run on kind 1.35 and 1.37 and on k3d with images built from the branch for PostgreSQL 18 (CLUSTER-TEST-RECORD.md there); not proved: the packaging of PostgreSQL 19, storage classes other than the local provisioner, an upgrade.

One pod is one KingresDB server (its primary and the standbys of other groups live inside it). The chart creates Kubernetes objects and nothing else: failover, fencing, standby building, membership and the settings of PostgreSQL stay in `kingresd` (ADR 0021). The chart never promotes, never restarts an instance and never deletes a pod or a volume claim.

**Lowering `servers` is not guarded by a drain in this chart** (the chart alone cannot do it safely): drain and remove the server first, then lower `servers` by exactly one; `helm upgrade --set servers=N-1` removes the pod at once, and the volume claim stays. The operator drains first.

## What it creates

| Object | Notes |
|---|---|
| StatefulSet `<release>` | `Parallel`, `OnDelete`, claims `Retain` (not values); init container `seed-setup-token`; container `kingresd` |
| Service `kingres-hl` (headless) | the stable name of every server, `<release>-<n>.kingres-hl.<namespace>.svc` (the server id, at most 63 characters); publishes not-ready pods |
| Service `<release>-client` | port 5432 of the ready pods |
| Service `<release>-console` | port 8091 (HTTPS) of the ready pods, `sessionAffinity: ClientIP` (a session lives on one server) |
| PodDisruptionBudget `<release>` | `maxUnavailable: 1` |
| NetworkPolicy `<release>` | ingress only; the servers among themselves (8091, 8092, 5432, 6432-6531), the console from the formation Job, the operator and your selectors, clients from your selectors |
| ServiceAccount `<release>` | no API token is mounted in the pods |
| ConfigMap `<release>-ca` | the public CA, if `tls.caCert` is set |
| cert-manager `Certificate` | only with `tls.certManager.enabled` |
| Formation Job and its config, service account, role and binding | Helm hooks (`post-install`, `post-upgrade`), deleted with the Job |
| Console Ingress | only with `ingress.console.enabled`; a hook ordered after the Job |
| ServiceMonitor | only with `metrics.serviceMonitor.enabled` |
| Secrets (`auth.generate` only) | `<release>-admin-bootstrap`, `-operator`, `-formation`, `-metrics`, kept on uninstall |

## What you must give (no default)

```yaml
postgresMajor: 18          # 18 or 19; never defaulted; cannot change after the install
resources:
  memory: 8Gi              # the container limit; the memory quota is derived from it
storage:
  size: 200Gi              # one claim per server
auth:
  existingSecret: prod     # the prefix of Secrets that you made (below)
tls:
  existingSecret: prod-rest-tls   # or tls.certManager (below)
```

The chart refuses to render, with a message that says what to set, when: the major is missing or not 18 or 19, the memory or storage size is missing, the memory is below 1 GiB x (1 + standbysPerGroup) or has a suffix other than Mi, Gi, Ti, there is neither `auth.existingSecret` nor `auth.generate`, there is no TLS source (the REST port is never served without TLS), `servers` is 2 without `acceptTwoServers`, the longest server id exceeds 63 characters (use a short release name and namespace), the image tag does not carry the major or moves (`latest`), `terminationGracePeriodSeconds` is below 150, `extraEnv` touches a setting that the chart owns, or the console Ingress is enabled without its required values, or an entry of `initial.networkRules` (from 0.3.1: `[{source: 10.244.0.0/16, description: pods}]`, a TLS password rule for a network, at most 16) is not a network of at least /8 (IPv4) or /32 (IPv6) or has host bits set (`10.1.2.3/16`: the message names the value and the network to write, `10.1.0.0/16`; `ingress.console.trustedProxyRanges` and `allowedSourceRanges` with host bits are not refused: the chart renders their network and the notes warn), or has a key other than `source` and `description` (0.3.0 refuses any entry: set the network access in the console after the formation). On `helm upgrade` against a live cluster it also refuses to change the major or the image variant and to lower `servers` by more than one.

## The Secrets

Make them yourself so that Helm never sees a value (production):

```sh
kubectl -n db create secret generic prod-admin-bootstrap --from-literal=admin-username=root_admin --from-literal=admin-password="$(openssl rand -base64 24)"
kubectl -n db create secret generic prod-operator --from-literal=password="$(openssl rand -base64 24)"
kubectl -n db create secret generic prod-formation --from-literal=key="$(openssl rand -base64 48)"   # at least 43 characters
```

`admin-password` is 12 to 1024 characters. The formation key is the root of the setup tokens: the token of a server is `hex(SHA-256("kingres-setup-token/1" 0x00 key 0x00 server-id))`, written by the init container into the volume only while the server is uninitialized; `kingresd` keeps an existing token file of at least 32 characters. The key is mounted in the init container only, never in `kingresd`; no secret value is in a pod's environment (except the metrics token, which can only read metrics). Delete the admin Secret after you changed the password in the console.

`auth.generate: true` makes the four Secrets on install with `lookup` and keeps them on uninstall. It is for trials only: it fails on `helm template` and on a dry run (they cannot look up, and would make values that match nothing in the cluster), and the generated values are stored in Helm's release Secret.

## TLS

The REST port is HTTPS only. Either `tls.existingSecret` (a `kubernetes.io/tls` Secret that also has `ca.crt`; the formation reads the CA from it) with names `localhost`, `*.kingres-hl.<ns>.svc`, `kingres-hl.<ns>.svc`, `<release>-console`, `<release>-console.<ns>`, `<release>-console.<ns>.svc`; or `tls.certManager.enabled` with `tls.certManager.issuerRef`, which makes one Certificate with those names plus `tls.extraDnsNames`. The certificate is one for the whole cluster (a StatefulSet template cannot name a different Secret per pod); every server of a cluster already fully trusts every other (design 8.3). `kingresd` reloads the REST certificate when its files change, without a restart (checked on kind: about 40 seconds after the Secret changed, same pod, no restart; a Secret volume itself takes up to about a minute to update), so a renewal needs no restart of the pods.

## How the cluster forms

The pods start empty. After the install the Job `<release>-formation` runs the command `kingres-operator form` from the operator image (`formation.image`), which reads `/etc/kingres/formation/formation.json` (the non-secret facts: names, the server count, the quota, the initial settings, the names of the Secrets), and:

1. waits for the pods and checks that the StatefulSet owns them;
2. initialises server 0 with its derived setup token and the first administrator;
3. adds every other server, one at a time, with its derived token and its certificate pin, which it reads from two independent channels that must agree (the pod's log through the Kubernetes API and the setup state over TLS); there is no unpinned join;
4. applies the `initial` values once (network rules, automatic failover, the CA key escrow) and records the formation in the ConfigMap `<release>-formation-record`.

If the Job is killed more often than `formation.backoffLimit` allows (found on kind: four hard kills of its pod), it ends `Failed` and Helm marks the release `failed`; nothing is lost: the record in `<release>-formation-record` says how far it got, and `helm upgrade` with the same values runs the Job again, which resumes (`initCluster` is never sent twice). If the record says `Complete` and the pods are empty (the volumes were replaced), the Job stops with `FormationRecordedButPodsEmpty` and sends nothing; delete the record only if you want a new cluster in them.

A scale-up (`helm upgrade --set servers=5`) creates the pods and the `post-upgrade` Job adds them. The command `kingres-operator form` is part of the operator image; the chart needs no running operator, only that image at install time.

## Memory

`resources.memory` is the container limit and request (equal). The quota given to the cluster is `floor(limit x 0.5 / (1 + standbysPerGroup))`, at least 512 MiB, so the shared buffers of all instances of a pod are 12.5 percent of the limit; the rest is for backends, the file cache that the container is charged for, `/dev/shm` and the headroom for the worst case after a failover. Size a pod for that worst case. Since 0.3.0 `kingresd` reads the memory limit of the container as the memory of the server (checked on kind, test T10). The use of the memory profiles of phase 20 inside a pod has not been tested. There is no CPU limit by default (a limit throttles PostgreSQL).

## Stopping, probes, security

A pod gets 180 s to stop (the stop of `kingresd` and of its instances takes about 135 s at worst); a stop that is cut short is a crash recovery. Startup and liveness use `/api/v1/healthz`, which `kingresd` serves only after its instance is resumed (up to 2 minutes), so the startup probe waits up to 300 s; liveness never looks at PostgreSQL (a kill of the container is a hard stop of every instance). Readiness uses `/api/v1/readyz` and takes a server whose own primary has failed over to another server out of the client Service. The pod meets the Pod Security Standard "restricted" (verified on kind and k3d: the pods are admitted in a namespace that enforces it): uid and gid 10001, `fsGroup` 10001 with `OnRootMismatch`, read-only root file system, an `emptyDir` on `/tmp` and an in-memory one on `/dev/shm`, all capabilities dropped, no privilege escalation, `RuntimeDefault` seccomp, no API token. The image is amd64 only, so the pods are pinned to `kubernetes.io/arch: amd64`.

## What a chart alone cannot do safely

The operator exists for these three; with the chart alone they are procedures you do:

- **Scale down.** A StatefulSet removes its highest pod without draining the server. First `kingres-cli server drain <id> --remove-when-done --yes`, wait for the task, then lower `servers` by exactly one.
- **Upgrade.** A new `appVersion` changes the template and restarts nothing (`OnDelete`). Delete the pods one at a time, the manager leader's server last, each only when the previous server is healthy and its standbys are in sync, then update the extensions as in [docs/guide/upgrade.md](../../../docs/guide/upgrade.md).
- **A change of the memory limit** is restarted the same way, one server at a time.

Also: a snapshot of the volumes is not a backup of a cluster of several groups; volume claims and the Secrets are never deleted by the chart (`helm uninstall` leaves them, and a new install with the same name in the same namespace adopts the cluster); a namespace holds one cluster (the headless Service name is fixed); no autoscaler on the StatefulSet; no service mesh sidecar.

## The console Ingress (off by default)

`ingress.console.enabled` creates one Ingress for the console after the formation. The console and the REST API are one origin and one port, so the Ingress carries both; setup calls are refused by `kingresd` after the formation. The chart does not render it without a class, a host, a TLS Secret, `allowedSourceRanges`, `trustedProxyRanges` (they become `KINGRES_TRUSTED_PROXIES`: without it every browser behind the Ingress shares the controller's address in the sign-in limit; the ranges must name the pods of the controller and may not be wider than /8 for IPv4 or /32 for IPv6) and, with the network policy, `controllerSelector`. `trustedProxyRanges` without the network policy is refused unless `acknowledgeNoPolicy` is set: without the policy any pod of the namespace could forge a client address.

**Every preset enforces `allowedSourceRanges`, or the values are refused.** `nginx`: the annotation `whitelist-source-range` (and HTTPS to the backend, cookie affinity, backend verification with the Secret `verifyBackendCaSecret`). `traefik`: Traefik has no such annotation, so the chart makes a Middleware `<release>-console-allow` (`ipAllowList`, API `traefik.io/v1alpha1`) from the ranges and attaches it; a cluster that does not serve that API is refused. `generic` sets nothing and enforces nothing, so it is refused unless you set `sourceRangesEnforcedExternally: true`, which says that you enforce the ranges yourself (a firewall, a load balancer). For Traefik the scheme of the backend, the sticky cookie and the servers transport are annotations of the console Service, and the chart puts them there (`traefik.serversTransport`: an object of Traefik that you make). The presets were tested on ingress-nginx v1.15.1 (kind) and Traefik 3.6 (k3s 1.35 on k3d).

**Your own annotations** (`ingress.console.annotations`) are added and never override the preset; the chart refuses a key with `snippet` (a configuration snippet runs in the controller with its rights), a key that the preset sets, any `proxy-ssl-*` or `backend-protocol` (they would weaken the check of the backend), `whitelist-source-range`, `allowlist-source-range` and the Traefik `router.middlewares` (the restriction of the source), `ssl-redirect`, `force-ssl-redirect`, and the Traefik `router.entrypoints`, `router.tls` and `router.tls.*` (the console is never served over plain HTTP).

**The Ingress is a Helm hook**, so Helm does not track it: `helm uninstall` leaves it (delete it with `kubectl`), and switching `ingress.console.enabled` to `false` with `helm upgrade` does not remove it by Helm. The formation Job of that upgrade does: while the Ingress is off its role may `get` and `delete` exactly `<release>-console` (and the Middleware `<release>-console-allow`), and it deletes them only when they carry the labels of this release and a hook annotation; an object of the same name that someone else made is left alone. Check with `kubectl get ingress` after turning it off.


### The preset traefik: what the source restriction sees, and the API

- **Traefik judges the TCP peer.** The `ipAllowList` that the chart makes has no `ipStrategy`, so Traefik compares `allowedSourceRanges` with the address of the connection that reaches it and ignores `X-Forwarded-For` (a client cannot forge it by a header). Behind a load balancer that translates the source address, or with `externalTrafficPolicy: Cluster` on the Service of Traefik, that address is a node or the balancer: the list then refuses everybody, or accepts everybody when the ranges include the node network. Make the source reach Traefik unchanged: `externalTrafficPolicy: Local` on the Service of Traefik, or a balancer that speaks the PROXY protocol with Traefik told to trust it. Behind a layer 7 proxy in front of Traefik the peer is that proxy: put the proxy network in `allowedSourceRanges` and restrict the clients at the proxy. `kingresd` reads the client address differently (the right-most untrusted entry of `X-Forwarded-For`, only from `trustedProxyRanges`); the two can disagree about who the client is, and neither can be forged. The run that proved the Middleware is in `kingres/deploy/test/chart/CLUSTER-TEST-RECORD.md`.
- **The API has to be known when the chart is rendered.** The preset traefik needs `traefik.io/v1alpha1`. Helm learns it from the cluster on `helm install` and `helm upgrade`; without a cluster (`helm template`, `helm lint`, Argo CD rendering with its own client) pass it: `helm template ... --api-versions traefik.io/v1alpha1` (Argo CD: `spec.source.helm.apiVersions`). Without it the chart refuses with a message that names the API (`helm lint` prints that as an INFO line and still reports 0 charts failed).
- **Leaving the preset.** A Middleware that an earlier release with the preset traefik made is a hook that Helm does not track. When the preset is another one, the formation Job of the upgrade removes `<release>-console-allow`, by name, only if it carries the labels of this release and a hook annotation (its role may get and delete that one name); the operator does the same with the Middleware it made.

## Values

All values are documented in [values.yaml](values.yaml) and checked by [values.schema.json](values.schema.json).

## Known limits

See "Known limits of the first version" in [docs/guide/kubernetes.md](../../../docs/guide/kubernetes.md): drift of the objects of the operator is found by a hash, the operator pod has no NetworkPolicy of its own (the guide gives one), the replacement of the CA has no overlap, and what the cluster tests proved and did not prove (the packaging of PostgreSQL 19, storage classes, upgrades).

## Change data capture (`cdc.*`, `secrets.keySecret`; from 0.6.0)

`cdc.enabled: true` adds the container `cdc-runner` (image `kingres/cdc-runner`, the tag of the cluster's version unless `cdc.runner.tag` is set, always pinned by `cdc.runner.digest`, which `cdc.enabled` requires) to every server pod, with the volumes `cdc-run`, `cdc-state` and, with `cdc.drivers`, `cdc-drivers`; `kingresd` gets `KINGRES_CDC_SOCKET`. The sidecar's memory is `maxRunners x (heapMB + 512) + 128` MiB and the chart refuses a lower `cdc.runner.resources.memory`. `cdc.drivers` (at most 6 entries of `kind`, https `url`, `sha256`, optional `authSecret`) makes the init container `fetch-cdc-drivers`. `cdc.egress.restrict` adds an egress part to the NetworkPolicy (it needs `networkPolicy.enabled`). `secrets.keySecret` mounts the root key of the credential store into `kingresd` only. `extraEnv` may not set `KINGRES_CDC_*` or `KINGRES_SECRETS_KEY_FILE`. With `cdc.enabled` off the template is unchanged. Details and the limits: [kubernetes.md](../../../docs/guide/kubernetes.md), "Change data capture on Kubernetes".
