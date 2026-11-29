<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0039: The key set is files owned by root, and a key is endorsed or retired by a signed statement that names it and expires

- Status: Proposed
- Date: 2026-11-29 (revised 2026-11-29 after the security review)
- Source in architecture.md: "Phase 19: upgrade of a cluster from the console", tasks 2, 4 and 5, decisions U7 and U8; the design to be confirmed that [ADR 0037](0037-the-cluster-trusts-a-set-of-release-keys-rotated-in-the-standard-way-and-added-by-an-administrator.md) left open; design in [../design/cluster-upgrade-phase19.md](../design/cluster-upgrade-phase19.md), code in [../../verifier/internal/upgrade](../../verifier/internal/upgrade)

## Context

ADR 0037 decided that a server trusts a set of release keys, that an ordinary rotation needs no action, that an administrator may add a key, that a key without an endorsement needs a local step run as root on each server (U8), and that a key reaches the root-owned set only through the helper. It left the form of the set, of the endorsement and of the retirement open. Those forms are what a reviewer has to read, and what the release tool has to produce. The security review of the first version found that an endorsement without an expiry can be replayed to bring back a key the project dropped, and that a retirement that anybody with the service's rights can make, and that nothing can undo, lets a compromised service roll the trust back to an old key or stop upgrades for good.

## Decision

1. **The set is three kinds of file, all owned by root and written by nobody else.**
   - Shipped: `/opt/kingres/share/release-keys/<fingerprint>.key`, installed by the package. One key string (`kingres-verify-release+<key id>+<base64>`) and a newline. A package may also ship `<fingerprint>.retired`, which retires that key for every server that installs the package (the project's answer to a compromise does not wait for an operator on every server).
   - Added: `/var/lib/kingres-upgrade/keys/<fingerprint>.key` with the lines `key:`, `added:`, `how: endorsed|local`, and `endorsed-by:` for an endorsed key. Written by the helper only (a link made from a flushed temporary file, so a file is never replaced).
   - Retired: `/var/lib/kingres-upgrade/keys/<fingerprint>.retired`, a marker with the time and who. It can be written for a shipped key too.
   - Seen: `/var/lib/kingres-upgrade/seen/<fingerprint>`, written by the helper for every key that the installed package ships, at every start of the helper, before an install and before a key is added; never removed.
   - **Trusted = shipped + added - retired.** `<fingerprint>` is the lower case hex SHA-256 of the 32 byte public key, the value the project publishes next to the key. A file whose name looks like a key file and is not the fingerprint of the key in it is refused; any other name in the directories is ignored and shown by `status` as a stray, so that one stray file (an `.rpmnew`, an editor file) does not stop the upgrade channel. A file or a directory that is not owned by root, or that group or others can write, **and every parent directory up to `/`**, makes the set unreadable, and an unreadable set trusts nothing. The shipped directory must exist.
2. **Every key is checked as a key**: Ed25519, the canonical encoding of a point on the curve, not of small order (`internal/edkey`), and given as the full key string so that the key id is checked against the name and the key. Two keys of the set may not have the same key id (the signed note names a key by name and id).
3. **A release is accepted when its note carries a valid signature of a trusted key** (`signednote.Verify`: signatures of unknown keys are ignored, a signature of a trusted key that does not verify refuses the note). A retired key is not in the list that is passed, so a release signed only by it is refused. The keys are read again under the lock before an install.
4. **A statement** is a signed note of the format of the release's own notes whose text is a header line that names its purpose, what it is about, and two dates:

   ```
   kingres-release-key-endorsement/1        kingres-release-key-retirement/1
   key: <key string of the new key>         fingerprint: <fingerprint of the key to retire>
   fingerprint: <fingerprint of that key>   created: YYYY-MM-DD
   created: YYYY-MM-DD                      not-after: YYYY-MM-DD
   not-after: YYYY-MM-DD
   ```

   It is signed by a trusted key that is not retired. It is valid from a day before `created` until two days after `not-after`, and may not be longer than 400 days: an old statement cannot be replayed for ever, and a statement for one purpose is not another. The text is compared with the canonical text for what it names, byte for byte. The release tool makes the statements (`SignEndorsement` and `SignRetirement` are the functions; the subcommands are part of the release-side increment).
5. **Adding a key over the socket** (`key-add`) needs an endorsement valid today, and is refused for **a key that was retired or that a package once shipped** (a key that the project dropped is not brought back by an old statement, whatever it says; root adds it on the server with `keys add-local` if that is meant, and `keys unretire` brings back a key that is marked retired). An endorsed key is recorded with who signed.
6. **A key that is not endorsed** is added only by the local command run by root (`kingres-upgrade-helper keys add-local`): it prints the key and the fingerprint, says that the fingerprint is then the only check, and adds the key when the operator types the fingerprint back (or gives `--fingerprint`). It writes an audit line. The helper's socket has no operation that adds a key without an endorsement.
7. **Retirement over the socket** (`key-retire`) needs a **retirement statement of the project** valid today and signed by a trusted key **other than the one that is retired** (a compromised key would not retire itself). The last trusted key cannot be retired. A retirement statement for a fingerprint that is not in the set is kept as a marker, so that an endorsement of that key shown later is refused; at most 64 such markers are kept, and the markers are not counted against the limit of the key directory, so a flood of statements cannot make the directory unreadable. The key directories are read through the objects that were checked (the real path, the opened directory and file compared with what was checked). **A retirement needs one other trusted key**, not the retired key's own signature and not two keys (the holder of a stolen key that is not retired yet can still retire the good new key; root's `keys unretire` undoes it; design question Q20). **An administrator's click alone does not retire a key over the socket** (this differs from the first reading of ADR 0037, "an administrator can retire a key": a retirement that the service can make by itself, and that nothing undoes, lets a compromised service roll the set back to an old key or stop every upgrade). To retire a key without a statement of the project, root runs `kingres-upgrade-helper keys retire` on each server; root can undo a retirement with `keys unretire` (a retirement that a package ships is undone by a package). The local commands take the same lock as the socket, and the rule about the last key is checked under it.
8. **The console's view** (cluster-wide state per key: pending, trusted, retired, and per server) is kept by `kingresd` from the answers of the helpers' `status`; a key that an administrator added in the console without an endorsement is a *pending* record of the control plane, trusted by no server until the local step ran there.

## Consequences

- An ordinary rotation: the next key is shipped by the release that is signed with the current one, so servers that install it trust the next key; no endorsement is needed for a key that arrives in a package. The retirement of the old key is shipped the same way, in a later release.
- An administrator session (or a compromised `kingresd`) can add a key only with an endorsement by a key that servers already trust and that is valid today, and cannot retire a key without a statement of the project, so it cannot roll the set back or stop an upgrade by retiring keys.
- A compromised release key cannot endorse its own successor safely: when the key is lost or compromised, the next key is not endorsed, and every server needs the local step. This is the price of U8 and is stated in the console. The same compromise is answered in the next package by a shipped retirement.
- The statements expire, so the project must publish a fresh endorsement for a key that is still not in the packages after a year; the rotation overlap of ADR 0037 is shorter than that.
- The set is plain files, so `ls` and `cat` show what a server trusts, and the package manager's verification of its own files (`dpkg --verify`, `rpm -V`) covers the shipped part. `/opt/kingres/share` and the directories above it must be owned by root and not writable by others; the helper checks it at every install.
- There is no expiry of a key and no revocation list that is fetched; the project's announcement, the shipped retirement and the operator's local retirement are the mechanism.

## Alternatives considered

- **One file with all keys:** a rewrite of the file is not atomic against a reader that reads it while it changes, and a single bad line stops everything; one file per key is added with one link.
- **A database table that `kingresd` writes, mirrored to root:** `kingresd` is what the file must not trust.
- **The key in the signed sums, as a new "key list" file:** the trust root would be the set it describes; rejected by ADR 0037 ("the key that verifies a release is never fetched").
- **A threshold of several endorsements:** stronger against one stolen key, and a second signing key and a ceremony the project does not have; recorded as a possible later hardening.
- **The new key signs its own endorsement as well (proof of possession):** it would show that the owner of the new key agreed; the endorsing key already vouches for the owner. Not needed for the security of the set; kept as an open question to the owner in the design.
- **A retirement by an administrator over the socket:** the console could retire a key with one click, as ADR 0037 says; rejected here because it lets a compromised service rob the servers of their only good key or pin them to an old one, and because it cannot be undone from the socket. The owner may decide otherwise (design, question Q17).
- **A counter or a sequence number in the statements:** needs state that the project and each server agree on; dates and the "once shipped" record give most of the protection.
