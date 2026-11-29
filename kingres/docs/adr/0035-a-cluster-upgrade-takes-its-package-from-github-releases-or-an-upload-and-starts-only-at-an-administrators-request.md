<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0035: A cluster upgrade takes its package from the GitHub releases of the project, or from an upload, and starts only at an administrator's request

- Status: Accepted
- Date: 2026-11-29
- Source in architecture.md: "Phase 19: upgrade of a cluster from the console", decisions U1, U5 and U6; decided by the project owner on 2026-11-29

## Context

Upgrading is a manual procedure today ([../guide/upgrade.md](../guide/upgrade.md)). The project owner asked for the console to upgrade the cluster from a package, to ship with release 0.3.0. The releases of the project are published on GitHub (`KingresDB/Kingres`, tags `kingres-<version>-pg18` and `kingres-<version>-pg19`); each release page holds the Debian package and the image archive of its major, from the release after 0.1.1 also an RPM per target, and `kingres-SHA256SUMS` with its signed note ([../dev/releases.md](../dev/releases.md), [../../packaging/README.md](../../packaging/README.md)). There is no apt or dnf repository ([../guide/limitations.md](../guide/limitations.md)). The container image is published on Docker Hub, not on GitHub.

## Decision

1. The default source of a package is the GitHub releases of the project. The console shows that a newer, published, non-pre-release version of the cluster's PostgreSQL major exists, and fetches and verifies it.
2. GitHub is a transport that is not trusted. A fetched package is accepted only when its checksum is in the sums file and the signed note of that file verifies with a release key that the installed product trusts (ADR 0037). Nothing is taken on trust from GitHub.
3. An upgrade starts only when an administrator starts it. The cluster may check for a newer release, and may fetch and verify it, but installs nothing by itself.
4. A cluster without outbound access is upgraded by upload: the administrator uploads the same signed files (the package for each platform in the cluster, the sums file and its note) in the console, by REST or with `kingres-cli`. From there the path is the same as for a fetched release: the same verification on every server, the same preflight, the same run.

Recommended in the same phase, to be confirmed in the design and not part of this decision: the manager leader fetches once and distributes the file over the internal API, so that one server needs an outbound connection and every server still verifies the file itself.

## Consequences

- The check for a new version sends a request to GitHub that shows the address of the cluster to GitHub, and an unauthenticated request to the GitHub API is rate limited. The check and the fetch are settings that can be switched off, and the interval is set.
- A server needs HTTPS access to GitHub, with proxy settings, where the fetch is done; a cluster without it uses the upload.
- Tests do not depend on the network: they use a fake release server. One recorded manual run against a real release is needed before the phase is called done.
- A container deployment is not upgraded by the console; the console shows its installed version and says that the image has to be replaced.
- Whether the root-owned helper may install what the console fetched is ADR 0036; which keys are trusted is ADR 0037.

## Alternatives considered

- **Upload only** (the first recommendation of the phase): the administrator downloads and uploads. It needs no outbound access, and it is kept as the path for clusters that cannot reach GitHub.
- **A package repository** (apt or dnf): the standard way, but it does not exist, and building and operating one is a separate project decision ([../guide/limitations.md](../guide/limitations.md)).
- **An automatic upgrade without an administrator**: rejected by the owner; an upgrade restarts every database of the cluster and has a pause of writes per group.
