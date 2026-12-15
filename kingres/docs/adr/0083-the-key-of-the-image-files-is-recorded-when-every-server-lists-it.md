<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0083: The key of the image files is recorded as trusted when every server lists it

- Status: Accepted (decided on the recommendation of the implementer for the patch release 0.5.1)
- Date: 2026-12-15
- Source: issues 88 and 89; amends [ADR 0080](0080-a-server-that-runs-from-an-image-reads-the-release-keys-of-its-image-for-the-key-state-of-the-cluster.md), decision 5.

## Context

ADR 0080 has each server of an image read the key files of its image and report them, and says that the project key becomes trusted on an image cluster when an administrator adds its key string (`upgrade key add --key-string`). Nobody does that in a cluster that is not driven by an operator: the Servers table shows "Trusted keys: 1" for every server, the table of the cluster (`kingres_cp.upgrade_key`) stays empty, `GET /upgrade/keys` answers no item, the fetch fails with "no release key is trusted" and the preflight blocks P2 and, because the signed manifest cannot be verified, every check that needs it.

## Decision

1. `reconcileKeys` also records a key that the table does not know at all (not even as retired) when every server of the cluster lists it as trusted from the key file of its image, with the same key string on every server, and the string is the key of its fingerprint. The row is `trusted`, added by `image`.
2. The evidence is the same as in ADR 0080: files of the image that the servers read under the rules of that ADR. A key that is only in the database is still not trusted; a key one server lacks, or any server reports as retired, or that was ever in the table, is not recorded. The key string travels in the internal peer status (`key_string` of a key entry, filled only by a server of an image).
3. A signed note that no trusted key signed is refused with a message that names the key ids that signed it and the keys that the cluster trusts.

## Consequences

- An image cluster verifies the signed files of a release with the project key without any step of the administrator, with or without an operator.
- A rotation to a key that the image does not ship yet still arrives with the next image; retirement on an image cluster is unchanged.
- No REST contract change.
