<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# Shipped release keys (the directory `release-keys` holds nothing but the key files)

The packages put every file of this directory into `/opt/kingres/share/release-keys/`, where the upgrade helper reads them as the shipped part of the set of
keys that a server trusts (ADR 0039; `kingres/docs/design/cluster-upgrade-phase19.md`, section 7).

- `<fingerprint>.key`: the key string of a release key and a newline, nothing else. The name is the fingerprint (SHA-256 of the public key, 64 hexadecimal digits).
- `<fingerprint>.retired`: a retirement that this release ships: `retired: <RFC 3339 time>` and `by: <reason>`, each with a newline.

Nothing else may be here: `kingres-release-tool keys-check --dir kingres/packaging/release-keys --key-file KEY...` (run by `release.sh` before the first build)
reads the directory with the code of the helper, refuses a stray file, and refuses a release that is signed with a key that is not here or is retired.

To rotate: add the next key's file in release N (signed with the current key), keep both here, sign release N+1 with both keys (`release.sh --key-file` twice), and
ship the retirement of the old key in a later release (`ShippedRetiredFile` of `kingres/verifier/internal/upgrade`). A key that is not endorsed by a trusted key is
never added here on the author's word alone: see the compromise row of the design.
