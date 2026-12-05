<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Pinned tools of the chart checks

The checks of `kingres/deploy/helm/kingres-cluster` use two programs that are not in the repository. Each is a published release archive with the SHA-256 that its project publishes; check it before use and put each archive in a new directory of its own.

| Tool | Version | Archive | SHA-256 | Where the digest is published |
|---|---|---|---|---|
| helm | v3.22.1 | `helm-v3.22.1-linux-amd64.tar.gz` | `896cf63684a42a723d61c980369d6e588330927deb13676ca0d85006dd6da0ea` | the release notes of `github.com/helm/helm` at `v3.22.1` (the line "Linux amd64"), and `<archive>.sha256sum` at `get.helm.sh` |
| kubeconform | v0.8.0 | `kubeconform-linux-amd64.tar.gz` | `9bc2bffbf71f261128533edaf912153948b7ff238f9a531ae6d34466ec287883` | the file `CHECKSUMS` of the release `v0.8.0` of `github.com/yannh/kubeconform` |
| Kubernetes JSON schemas | commit `e62c03bd5a52fd34ff6ac28d083e2a300e0ae7c1` of `yannh/kubernetes-json-schema` | files `v<k8s>-standalone-strict/<kind>.json` for 1.35.0, 1.36.0, 1.37.0 | pinned by the commit (git's own hashing) | `fetch-schemas.sh` |

Record of the fetch (2026-11-30): `get.helm.sh` did not answer from the build machine, so the helm archive came from the mirror `repo.huaweicloud.com/helm/v3.22.1/` and was accepted only because its SHA-256 equals the one published in the release notes of the project (the mirror is not trusted, the digest is). The kubeconform archive came from the project's release page. Both were checked with `sha256sum -c` before they were unpacked; the check printed `OK`.

Check: `sha256sum -c` with the lines

```
896cf63684a42a723d61c980369d6e588330927deb13676ca0d85006dd6da0ea  helm-v3.22.1-linux-amd64.tar.gz
9bc2bffbf71f261128533edaf912153948b7ff238f9a531ae6d34466ec287883  kubeconform-linux-amd64.tar.gz
```

The Kubernetes range of the checks (1.35 to 1.37) is the assumption "the three newest minor versions" of decision K-d, fixed at the release of 0.3.0; the chart's `kubeVersion` is `>=1.35.0-0`. Change the range in `Chart.yaml`, `check-schemas.sh` and `fetch-schemas.sh` together when a later release moves the range.

## The mirror, and what to do next time

The helm archive of v3.22.1 was fetched from the mirror `repo.huaweicloud.com` only because `get.helm.sh` did not answer from the build machine on 2026-11-30. A mirror is not trusted: the archive was used because its SHA-256 equals the digest in the release notes of the helm project. **Next time prefer the official URL** (`https://get.helm.sh/helm-<version>-linux-amd64.tar.gz`), fall back to a mirror only when it does not answer, and in both cases check the digest published by the project before unpacking. Public, pinned, verified files may be fetched; this does not allow a token, the GitHub API with a token, or any write to GitHub.

## Cluster tools (added 2026-12-01)

| Tool | Version | File | SHA-256 | Where the digest is published |
|---|---|---|---|---|
| kind | v0.33.0 | `kind-linux-amd64` | `aee6151561422756b764a4ae28e7f44cda5af5a9eead3cc9985112b1de8d8e0d` | `kind-linux-amd64.sha256sum` next to the file in the release `v0.33.0` of `github.com/kubernetes-sigs/kind` |
| kubectl | v1.37.3 | `kubectl` | `9a1b55af2795b25dd288dbef62387db9b5530087ab918d28c6ad067f2e3cb07c` | `https://dl.k8s.io/release/v1.37.3/bin/linux/amd64/kubectl.sha256` |
| node image 1.35 | `kindest/node:v1.35.8` | image | `sha256:07b2536e30b803ed61d1677a79df6115f798ce64c80f9e22f6ed45afd09323c0` | the release notes of kind v0.33.0 |
| node image 1.37 | `kindest/node:v1.37.0` | image | `sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5` | the release notes of kind v0.33.0 |

Both binaries came from the official URLs (no mirror) and were checked with `sha256sum -c` before use. The cluster scripts (the ones that made the record in `CLUSTER-TEST-RECORD.md`) pull the node images by these digests.

## The second round (2026-12-01)

| Tool | Version | File | SHA-256 | Where the digest is published |
|---|---|---|---|---|
| k3d | v5.9.0 | `k3d-linux-amd64` | `06d8f25bc3a971c4eb29e0ff08429b180402db0f4dec838c9eac427e296800a0` | `checksums.txt` of the release `v5.9.0` of `github.com/k3d-io/k3d`, line `_dist/k3d-linux-amd64` |
| cilium-cli | v0.20.3 | `cilium-linux-amd64.tar.gz` | `b987ad0d195310d3fc96553aa7bcd41d1e97b64713ecdfee3eb48dd27e1ec7d7` | `cilium-linux-amd64.tar.gz.sha256sum` of the release `v0.20.3` of `github.com/cilium/cilium-cli` (fetched and checked, not needed in the end: the default CNI of kind v0.33.0, kindnet, enforces network policy, which the tests T17 and T11 showed with a positive and a negative control) |
| ingress-nginx manifest | controller-v1.15.1, `deploy/static/provider/kind/deploy.yaml` | the file | `2a3ae008c8786431115502644e77ab398fdebfb721a5d1195ed3089cde3299df` | the project does not publish a digest of the manifest; the digest is the one this run saw, and the manifest names its images by digest (`controller:v1.15.1@sha256:594ceea7...`, `kube-webhook-certgen:v1.6.9@sha256:01038e7d...`) |
| Traefik | 3.6.13 (`rancher/mirrored-library-traefik`), the one that k3s v1.35.5-k3s1 carries | | | the default image `rancher/k3s:v1.35.5-k3s1` of k3d v5.9.0 |

kind, kubectl and the node images are in the section above. All binaries came from the official release URLs and were checked with `sha256sum -c` before use.
