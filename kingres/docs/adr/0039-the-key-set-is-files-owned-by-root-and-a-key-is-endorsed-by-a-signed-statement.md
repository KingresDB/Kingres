<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0039: The key set is files owned by root, and a key is endorsed by a signed statement that names it

- Status: Proposed
- Date: 2026-11-29
- Source in architecture.md: "Phase 19: upgrade of a cluster from the console", tasks 2, 4 and 5, decisions U7 and U8; the design to be confirmed that [ADR 0037](0037-the-cluster-trusts-a-set-of-release-keys-rotated-in-the-standard-way-and-added-by-an-administrator.md) left open; design in [../design/cluster-upgrade-phase19.md](../design/cluster-upgrade-phase19.md), code in [../../verifier/internal/upgrade/keys.go](../../verifier/internal/upgrade/keys.go)

## Context

ADR 0037 decided that a server trusts a set of release keys, that an ordinary rotation needs no action, that an administrator may add a key, that a key without an endorsement needs a local step run as root on each server (U8), and that a key reaches the root-owned set only through the helper. It left the form of the set, of the endorsement and of the retirement open. Those forms are what a reviewer has to read, and what the release tool has to produce.

## Decision

1. **The set is three kinds of file, all owned by root and written by nobody else.**
   - Shipped: `/opt/kingres/share/release-keys/<fingerprint>.key`, installed by the package. One key string (`kingres-verify-release+<key id>+<base64>`) and a newline.
   - Added: `/var/lib/kingres-upgrade/keys/<fingerprint>.key` with the lines `key:`, `added:`, `how: endorsed|local`, and `endorsed-by:` for an endorsed key. Written by the helper only (a link made from a flushed temporary file, so a file is never replaced).
   - Retired: `/var/lib/kingres-upgrade/keys/<fingerprint>.retired`, a marker with the time and who. It is kept as a record; it can be written for a shipped key too, and a package never ships one.
   - **Trusted = shipped + added - retired.** `<fingerprint>` is the lower case hex SHA-256 of the 32 byte public key, the value the project publishes next to the key. A file whose name is not the fingerprint of the key in it is refused. A file or a directory that is not owned by root, or that group or others can write, makes the whole set unreadable, and an unreadable set trusts nothing.
2. **Every key is checked as a key**: Ed25519, the canonical encoding of a point on the curve, not of small order (`internal/edkey`), and given as the full key string so that the key id is checked against the name and the key. Two keys of the set may not have the same key id (the signed note names a key by name and id).
3. **A release is accepted when its note carries a valid signature of a trusted key** (`signednote.Verify`: signatures of unknown keys are ignored, a signature of a trusted key that does not verify refuses the note). A retired key is not in the list that is passed, so a release signed only by it is refused.
4. **The endorsement is a signed note** in the format of the release's own notes, whose text is exactly

   ```
   kingres-release-key-endorsement/1
   key: <key string of the new key>
   fingerprint: <fingerprint of the new key>
   ```

   signed by a trusted key that is not retired. It names the key it is for, so it cannot be reused for another key; it has no expiry (the retirement of the endorsing key is how an endorsement is withdrawn: a retired key endorses nothing from then on). The helper adds an endorsed key on `key-add` and records which keys signed. The release tool makes the statement (`SignEndorsement` is the function; a subcommand `endorse` is part of the release-side increment).
5. **A key that is not endorsed** is added only by the local command run by root (`kingres-upgrade-helper keys add-local`): it prints the key and the fingerprint, says that the fingerprint is then the only check, and adds the key when the operator types the fingerprint back (or gives `--fingerprint`). It writes an audit line. The helper's socket has no operation that adds a key without an endorsement.
6. **Retirement** is a socket operation for the service user (it only reduces trust) and a local command. The last trusted key cannot be retired. A key is not deleted by either; removing a record is a file removal by root.
7. **The console's view** (cluster-wide state per key: pending, trusted, retired, and per server) is kept by `kingresd` from the answers of the helpers' `status`; a key that an administrator added in the console without an endorsement is a *pending* record of the control plane, trusted by no server until the local step ran there.

## Consequences

- An ordinary rotation: the next key is shipped by the release that is signed with the current one, so servers that install it trust the next key; no endorsement is needed for a key that arrives in a package.
- An administrator session (or a compromised `kingresd`) can add a key only with an endorsement by a key that servers already trust, which is no more than the project's own signing key can do, and can retire keys, which can stop an upgrade and cannot start one.
- A compromised release key cannot endorse its own successor safely: when the key is lost or compromised, the next key is not endorsed, and every server needs the local step. This is the price of U8 and is stated in the console.
- The set is plain files, so `ls` and `cat` show what a server trusts, and the package manager's verification of its own files (`dpkg --verify`, `rpm -V`) covers the shipped part.
- There is no expiry of a key or of an endorsement and no revocation list that is fetched; the project's announcement and the administrator's retirement are the mechanism.

## Alternatives considered

- **One file with all keys:** a rewrite of the file is not atomic against a reader that reads it while it changes, and a single bad line stops everything; one file per key is added with one link.
- **A database table that `kingresd` writes, mirrored to root:** `kingresd` is what the file must not trust.
- **The key in the signed sums, as a new "key list" file:** the trust root would be the set it describes; rejected by ADR 0037 ("the key that verifies a release is never fetched").
- **A threshold of several endorsements:** stronger against one stolen key, and a second signing key and a ceremony the project does not have; recorded as a possible later hardening.
- **The new key signs its own endorsement as well (proof of possession):** it would show that the owner of the new key agreed; the endorsing key already vouches for the owner. Not needed for the security of the set; kept as an open question to the owner in the design.
