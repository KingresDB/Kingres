<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0037: The cluster trusts a set of release keys, rotated in the standard way and added by an administrator

- Status: Accepted
- Date: 2026-11-29
- Source in architecture.md: "Phase 19: upgrade of a cluster from the console", tasks 2, 4 and 5, decisions U7 and U8; decided by the project owner on 2026-11-29 ("standard practice" and "added by an administrator"); the details below are the design to be confirmed in the review

## Context

The release signs `kingres-SHA256SUMS` into `kingres-SHA256SUMS.note` with one Ed25519 key, the release key of the verifier (key name `kingres-verify-release`). Its public key, key string and fingerprint are published in [../../verifier/README.md](../../verifier/README.md) ("The release key") and in the project wiki (page "The Verifier"). The README says the key has no expiry date and that a replacement is announced in the README and the wiki before a release is signed with it. The package ships the verifier binary (`kingres-verify`), but the public key is only in the documentation: no file of the installed product holds it today. An upgrade from the console needs the installed product to hold the key that it trusts, and needs a way to change it ([0036](0036-a-root-owned-helper-installs-only-packages-signed-by-a-trusted-release-key.md)).

## Decision

1. **The cluster trusts a set of release keys**, not one key: the keys that the installed package ships, plus keys that an administrator added. A release is accepted when its sums file carries a valid signature of a key in the set that is not retired. The key that verifies a release is never fetched from GitHub.
2. **The ordinary rotation needs no action.** A release signed with the current key ships the next key in its key set, so a cluster that installs it trusts the next key afterwards. For an overlap period releases are signed with both keys, so that a cluster on either side of the transition can verify them. The length of the overlap is an open point of the release process ([../dev/releases.md](../dev/releases.md)).
3. **A key is added by an administrator** (standard practice, decided by the owner): in the console, by REST and with `kingres-cli`, for `kingres_admin` only. The console shows the fingerprint, and the administrator confirms it against the fingerprint that the project publishes. Every addition, retirement and removal is in the audit log and is shown on the Upgrade page with who did it and when.
4. **Endorsement.** For a new key the project publishes a statement, signed by the current key, that the new key is a successor (a key transition statement). A key with a valid endorsement from a key already trusted is shown as endorsed. A key without one (the old key was lost or compromised) is shown as not endorsed, and the administrator is told that the fingerprint is then the only check.
5. **Retirement and compromise.** An administrator can retire a key, after which releases signed only by it are refused. When a key is compromised the project publishes the fact, the new key and its fingerprint in the verifier README and the wiki, and the operator retires the key and adds the new one by the fingerprint.
6. **The privilege boundary.** The helper of ADR 0036 installs whatever a trusted key signed, so whoever can add a key to the set that the helper trusts can install a package as root. `kingresd` runs as the unprivileged user `kingres`. The helper therefore reads its key set from a root-owned place that `kingresd` cannot write. A key reaches that place only through the helper, which accepts it when it is endorsed by a key already there. A key without an endorsement is installed by a local command run as root on each server, and the console says so.

## Consequences

- The package must ship the public key (a root-owned file); this is the first key of the set. Today it is not shipped.
- The release process must produce the endorsement and, in an overlap period, two signatures; the verifier and the release script follow.
- Tests: a rotation through a transition release; an added and endorsed key; an added key without endorsement; a retired key; a release signed by an unknown key; a forged endorsement.
- **A key that is not endorsed does not take effect from the console alone (decided by the project owner on 2026-11-29, U8).** It is recorded as pending and needs a local step run as root on each server: a command that shows the fingerprint, asks for confirmation, installs the key into the root-owned key set of that server and writes an audit record that the console shows. The reason: if the console alone could make a key trusted, an administrator session would be equivalent to root on every server. An endorsed key is added from the console and takes effect through the helper without a local step.

## Alternatives considered

- **One key compiled in, no rotation:** a lost or compromised key then has no way out except a manual replacement on every server.
- **Fetch the key from GitHub with the release:** makes the transport the root of trust; rejected by the owner's rule that GitHub is not trusted.
- **A key set that `kingresd` writes:** a compromised `kingresd` or a stolen administrator session becomes root on every server.
