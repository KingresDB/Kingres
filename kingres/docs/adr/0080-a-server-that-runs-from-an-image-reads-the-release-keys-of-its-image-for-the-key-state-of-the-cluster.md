<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0080: A server that runs from an image reads the release keys of its image for the key state of the cluster

- Status: Accepted (decided on the recommendation of the implementer, as the owner allowed for 0.4.0)
- Date: 2026-12-09
- Source: [../design/kubernetes-upgrade-image-run.md](../design/kubernetes-upgrade-image-run.md) (P2, section 4.4); ADR 0037 and ADR 0039 (the key set); ADR 0075 (the image run).

## Context

The image run of the operator upgrade (`cluster.upgrade.image`) needs the signed files of the target release in the store. `LoadRelease` and `VerifyNote` verify them against the keys of `kingres_cp.upgrade_key` whose state is `trusted`. A row of that table gets the state `trusted` in two ways only: `AddKey` with an endorsement (the helpers add the key), or `reconcileKeys`, which promotes a row when **every server's helper** lists the key as trusted (`Keys.States` reads the status of the helpers). `reconcileKeys` also never creates a row.

A server that runs from the container image has no helper (the image carries neither the helper nor its units, ADR 0036, design section 12), so it answers nothing for `Keys.States`. On a Kubernetes cluster no server answers, `reconcileKeys` finds no list for any key and leaves it `pending`, and an endorsed key cannot be added (`helper_absent`). So the project's own release key could never become trusted, no release could be verified, and the fetch refused with "no release key is trusted". The files of the key set were already in the image: `build.sh` stages `packaging/release-keys` into `share/release-keys` of the product tree, and the image copies the whole tree. Nothing read them.

## Decision

1. **The image holds the project's key files, owned by root and not writable by others.** The files are the ones of `kingres/packaging/release-keys`, in `/opt/kingres/share/release-keys` as in the packages. The Dockerfile makes `/opt/kingres`, `/opt/kingres/share` and the key directory root-owned with mode 755 and the files mode 644, and the build fails when there is no `*.key` file. The image test checks the content, the owner and the mode.
2. **`kingresd` of a server that runs from an image reads those files and answers the key state that a helper would answer.** The status of the server (`GET /upgrade/status` of the peer call, an internal call) carries `keys` from the files when the server runs from an image and its helper does not answer. The control plane counts such a server as having answered. `reconcileKeys` is not changed: the same rule as for helpers, a key is `trusted` when every server of the cluster lists it and none has retired it, `pending` until then.
3. **The reader is as strict as the helper where it matters.** The directory and each of its parents are directories of root that group and others cannot write; a file is a regular file (not a link), owned by root, not writable by others, at most 512 bytes, one key string and a newline, and named by the fingerprint of the key in it. A file that is not like that is **ignored with a warning** (logged once for each different set of warnings, not at every status call) and its key is not listed. A missing or unsafe directory lists nothing. A retirement file (`<fingerprint>.retired`) retires the key of its name even when its content cannot be read: a mistake must never bring a retired key back. A server that lists no key does not count as having answered, so the key stays `pending` (fail closed).
4. **A key that is only in the database is not trusted.** The files are the evidence, as the files of the helper are. A row that an administrator adds with `AddKey` still needs what it needs today: with an endorsement the helpers must be there; without one it stays `pending` until every server lists it, which on an image cluster means the image carries it. So the project key becomes `trusted` on an image cluster by: the administrator adds the published key string (`upgrade key add --key-string`, no endorsement), the next listing or the next pass of the upgrade job reconciles it. A key of another origin (a rotation to a key that the image does not ship yet) arrives with the next image, which is the same rule as for a package.
5. **A mixed cluster follows the same rule.** Package servers answer from their helpers and image servers from their files; the key is `trusted` only when all of them list it. The image run itself refuses a mix (P3), so this matters for the state while a cluster is being converted.

## Consequences

- The kind and image clusters can verify the signed files of a release with the project key, which the 0.4.1 upgrade needs.
- The internal peer status gains no member: `keys` and `fromImage` already existed; an older server that reports neither is unchanged. The REST contract and `kingres-cli` do not change.
- The trust root of an image cluster is the content of the image that the person chose to run, which is also where the binaries come from. The files can be changed only by someone who can change the image or the root file system of the container.
- A cluster whose image has no key file cannot trust any key and says so in the key list (no server lists it); the image build and the image test refuse such an image.

## Alternatives considered

- **Seed the table in a migration.** Not chosen: a released migration must stay as it is, a second source of the key would drift from the files, and a database row alone would be trust without evidence.
- **Let `kingresd` trust the files directly in `trusted()`, without the table.** Not chosen: the table is the cluster's record of the set (with the states of ADR 0037), and every server must hold a key before it counts.
- **Put a helper into the image.** Not chosen: ADR 0036; a root process in a pod is what the image avoids.
