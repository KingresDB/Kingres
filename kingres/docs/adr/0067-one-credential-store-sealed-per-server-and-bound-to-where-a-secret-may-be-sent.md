<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0067: One credential store, sealed per server, with each secret bound to where it may be sent

- Status: Accepted (the owner answered the five questions of the design on 2026-12-05: Q1 B, Q2 A, Q3 A, Q4 A, Q5 A)
- Date: 2026-12-05
- Source: [../design/credential-store-040.md](../design/credential-store-040.md) (sections 2 to 11 and the review in section 15); [ADR 0062](0062-the-stored-ldap-bind-password-is-held-out-of-0-3-0.md); [ADR 0055](0055-a-live-transfer-is-applied-by-kingresd-through-the-router-and-the-outgoing-direction-is-pushed-first.md); phase 16 design 4.3 and 4.3a; phase 22 design 8.5 and 17; phase 24 design R4

## Context

Release 0.4.0 must keep secrets of other systems and use them without a person: the login of another PostgreSQL server and the replication password of a transfer (phase 24), the keys of an object store and of an encrypted repository (phase 22), and, from 0.3.1, the LDAP bind password (phase 16). Three stores exist or are planned (the anchor store with a passphrase file, `internal/secretstore` of phase 16, a second store in the branch of phase 22), phase 24 has none and a transfer cannot start, and phase 24's rule R4 asks for a passphrase file on every server that a default install does not have. ADR 0062 showed that the weak point is not the sealed file but the place the secret is handed to: PostgreSQL wrote the matched `pg_hba.conf` line, password included, to its log.

## Decision

1. **One store for every secret KingresDB keeps for another system: `internal/secretstore`, in a v2 format with kinds** (`ldap.bind`, `backup.s3`, `backup.repokey`, `transfer.connection`, `transfer.role`). The store of phase 22 is removed before 0.4.0; phase 24 uses this one. The anchor credentials and the other keys of the product are not migrated.
2. **The root key is per server and never leaves it.** Each server seals what it receives under its own key. The key is a file by default; a setting may name a key file provided from outside the data directory. No key manager client is built in 0.4.0.
3. **Each secret is bound, in the authenticated data of its file, to what it may be sent to**, and every user checks the binding from the file at every use. A changed binding is a new secret entered by an administrator.
4. **Only the manager leader writes secrets to other servers**, proving its leadership, and only to the servers of the secret's audience; there is no operation by which a server reads a secret from another.
5. **Rotation is two-phase for every kind** (stage, check against the real system, activate) with no restart; deletion is a tombstone and is refused while an owner references the secret; a removed server is wiped when reachable and a rotation reminder is raised either way.
6. **A secret is never in the system database (not even a number derived from it), a task input, an audit entry, a response, a log, an argument, an environment variable or a formatted connection string.** Each user has a written last-metre path (design section 11), proven by a canary test over every place a secret could appear. The one exception that exists, the recovery sheet of a repository key, is bounded.
7. **A restored or cloned cluster has no secrets** and asks for them again; no export of the store is offered in 0.4.0.
8. **Every kind has its own gate**, independent of the LDAP gate of ADR 0062.
9. **For the push of phase 24 the exposure of the replication password on the target stays as the owner accepted it (R-P24-1) and is narrowed**: a dedicated connection closed after the statement, the target's statement logging and error logging switched off for the session where the login allows it, a visible acknowledgement where it does not, and a rotation of the role after the copy phase.

## Consequences

- One mechanism to review and test instead of three; phase 22's code and tests move over, phase 24 gains a store, phase 16's hook (0.3.1) gets its requirements (it fails closed).
- The sealing with the default key provider protects a **copy of the files**, not the service user, a database superuser, root, or a whole-directory file backup. The design says so, adds an external key provider (Q1 B) and does not claim more.
- A PostgreSQL superuser can read the store (the instances and the control plane share an OS user). This is accepted as for the CA key and the ledger keys; a split of users is not planned.
- Phase 22 changes (store, private key by file instead of environment, no fingerprint column) and phase 24 changes (binding, session settings, automatic rotation, the condition of R4) must follow; their designs get a dated note.
- A compromised leader is as strong as the administrators; a compromised member holds the secrets of its audiences.
- New REST operations (`listSecrets`, `getSecret`, `discardStagedSecret`, `rekeyServerStore`), a migration (`secret_ref`), alerts and metrics; every one comes with `kingres-cli`, the console, the guide and the wiki. The numbers are taken at merge.
- **[Needs verification]** V-S1 (the leader proof for a body that carries a secret), V-S2 (`PGPASSFILE` as a pipe), V-S3 (the session settings on targets 16 to 19), V-S4 (`require_auth` in the Go client). Each has a written fallback; none changes the decision.

## Alternatives considered

- **Keep three stores.** Three chances of a flaw, three formats, and phase 24's R4 condition cannot be met by a default install. Not chosen.
- **A cluster-wide key distributed to every server.** One compromised server then opens every file anywhere, and a change of leader can create a second key. Not chosen (phase 16 already rejected it).
- **Secrets in the system database, encrypted.** A restored or copied system database would carry them; the design keeps the database free of secrets. Not chosen.
- **Fetch by generation from any holder (phase 16's catch-up).** Any member could read every secret of any holder. Replaced by a leader push.
- **A built-in key manager client now.** More code and dependencies and one more credential to store; the provider interface leaves room. Deferred (Q1 C).
- **An export for disaster recovery.** A second portable copy of every secret under a passphrase. Not offered (Q3 A).
- **Refuse a push to a target that may log the password.** Safest, and blocks managed services. Not chosen: the owner answered Q4 A on 2026-12-05 (warn and require the acknowledgement at every start).

## Owner's answers of 2026-12-05

- Q1 = B: the default key file plus the setting `secrets.keyFile` for a key provided from outside; no KMS or Vault client in 0.4.0.
- Q2 = A: the anchor credentials of the ledger are left alone (decided by the coordinator as recommended).
- Q3 = A: no export of the store; only the one-time recovery sheet of the repository key.
- Q4 = A: warn, and require the acknowledgement `target_may_log_password` at every start of a push; automatic rotation of the replication password after the copy phase.
- Q5 = A: the bound that a PostgreSQL superuser can read the store is accepted, stated in the guide, with the alert `secretReadableByDbRole`.

## Implementation (2026-12-06)

The store itself was built on the branch `040-credstore`: [design section 17](../design/credential-store-040.md) is the record of what exists, of the four verifications (V-S1 to V-S4: the leader proof is the policy `LeaderOnly` with an optional fence; a pipe as the password file is refused by libpq, so the 0600 file on a memory file system stays; the session settings of the push work on PostgreSQL 18 and 19; the Go client has `require_auth`), of the departures from the design (no process umask, the setting is the config key `secrets-key-file`, a confirmation operation for the rotation reminders) and of what phases 22, 24 and 16 must change. Nothing of this ADR changed; the contract number is 0.43.0 and the migration number 0050 (taken at the merge into the 0.4.0 integration branch).

## Note of 2026-12-06: the hook reads the new formats

The fallback of the review of 9732ccdda6 (`Rekey` and an external key file refused while a stored LDAP bind password exists or may be used, `ErrRekeyLDAP`) is lifted. The library `kingres_ldap_password` now reads the key ring (`KSK2`), an external key file (the new setting `kingres_ldap_password.key_file`, written by `kingresd` from `secrets-key-file`), the v2 file of the kind `ldap.bind`, and still the file of 0.3.x. It re-reads the files up to three times when a login meets a rekey half way, and fails closed with a fixed reason otherwise. The decision itself (what is stored, who may read it, the binding, the key per server) is unchanged. Details: [design section 18](../design/credential-store-040.md). What the library cannot check: an instance that was not restarted since the upgrade still runs the old library; the upgrade procedure restarts every instance.
