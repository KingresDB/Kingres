<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# The credential store

Written for release 0.4.0 (the store itself; the features that use it come with their own phases: backups to an object store, live data transfer, and the LDAP bind password of 0.3.1). The design is [credential-store-040.md](../design/credential-store-040.md), the decision [ADR 0067](../adr/0067-one-credential-store-sealed-per-server-and-bound-to-where-a-secret-may-be-sent.md).

KingresDB keeps secrets of other systems and uses them without a person: the access key of an object store, the key of an encrypted backup repository, the login of another PostgreSQL server, the replication password of a transfer, the bind password of an LDAP rule. They all live in one store. This page says what protects them, what does not, and what you do.

## What protects a secret, and what does not

Read this before you store anything.

- Each server seals every secret it holds under **a key of its own**. The key is made by the server, is never sent to another server and is never in the system database.
- With the default key file (`/var/lib/kingres/secrets/store.key`) the key lies **on the same disk as the sealed files**. The sealing then protects a **copy of the files**: a base backup, a support bundle, a copy of the system database, a stolen disk image taken without the key. It does **not** protect against a person who can read both as the service user, and it does **not** protect against a file backup of the whole data directory, which takes the key with the files.
- A key file that you provide from outside the data directory protects the whole-directory backup and the stolen disk too (below). It protects nothing more against `root`.
- **A database superuser can read the store.** The PostgreSQL instances and the control plane run as the same operating-system user, so a superuser, or a member of `pg_read_server_files` or `pg_execute_server_program`, can read the key and the sealed files with `pg_read_binary_file`, `COPY ... PROGRAM` or an untrusted-language function. The roles that KingresDB makes never hold those rights. The alert `secretReadableByDbRole` names every other role that does, once an hour. This is the same bound as for the keys of the certificate authority and of the ledger; a separate operating-system user for the instances is not planned.
- **Root on the host reads everything.**
- The files are unlinked, not overwritten. On a journalling or copy-on-write file system, or on flash, the bytes can stay on the device: keep `/var/lib/kingres` on an encrypted volume, and use encrypted swap or none.
- A server that is **removed** keeps what it held until its store is wiped. KingresDB wipes it when it can reach it, and in every case raises the alert `secretRotationDue` for each secret that the server held. **The reminder is not the control: change the secret at the external system** (a new access key at the object store, a new login at the other server) and then confirm it (`kingres-cli secret confirm-rotated <secret> --server <id>`).

What a secret is bound to: every secret carries, inside its sealed file, the place it may be sent to (the endpoint and bucket, the host, port, database and user and the certificate authority, the LDAP servers and DNs). Whoever uses a secret compares that binding with what it is about to do, from the file, every time; a secret that was entered for one place is never sent to another. Moving a repository or a connection to another place is a new secret, entered again.

## Where the key lives

`secrets-key-file` in the config file (the setting `secrets.keyFile`) names a key file that you provide. It is read from the config file only: never from a flag or an environment variable. The file is read, never made: if it is missing, every secret on that server is `unreadable` and tasks that need one pause; nothing is regenerated. It holds 32 random bytes, mode `0600` and owned by the service user; a file owned by root with mode `0640` in the group of the service is accepted (what systemd credentials and a mounted Secret look like). Examples: a systemd encrypted credential (`LoadCredentialEncrypted=`, `$CREDENTIALS_DIRECTORY`), a Kubernetes Secret mounted as a file, a file on a volume of its own, a file that a Vault agent writes. A key manager of your own (KMS, Vault transit) is not built in; it would go behind the same seam.

**If you move from the default key file to your own,** the files are sealed under the old key. Put a key file that holds the old and the new key (the new one current) at ` + "`secrets-key-file`" + `, run ` + "`kingres-cli secret rekey <server>`" + ` so that every file is sealed under the new key, drop the old key from your file, and then delete ` + "`<data-dir>/secrets/store.key`" + `: while it is still there the check of the surroundings raises ` + "`secretSurroundingsUnsafe`" + `. The stored LDAP bind password follows the key: the library that gives it to the server at login (`kingres_ldap_password`) reads the key ring that a rekey leaves, the key file that you provide (`kingresd` passes its path to the instance as `kingres_ldap_password.key_file`) and the files of both formats, and a login that meets a rekey half way reads again instead of failing. **Restart the instances after you set or change `secrets-key-file`** (the setting of the library is read at the start of an instance; until then it reads the old key source, and a login with a stored password fails safely), and after every upgrade of the package (an instance that has not been restarted still runs the library of the release before).

A file of root with mode `0640` is read only when its group is the primary group of the `kingresd` process (on Kubernetes `runAsGroup` equal to `fsGroup`). The file holds exactly 32 raw bytes, with no line break at the end.

**Before `secret rekey` or a new `secrets-key-file`: restart every instance of the server** after an upgrade of the package. An instance that was started before the upgrade still has the older `kingres_ldap_password` library mapped, which reads neither a key ring nor a key file of your own, and would silently stop its stored-password logins. `kingresd` refuses the rekey ("restart the instance first", before any file is touched), and does not apply a `secrets-key-file` while such an instance runs (the store stays closed on that server and the log says why). See [upgrading](upgrade.md).

**Replace your key file atomically** (write a new file beside it and `mv` it over the old one; a Kubernetes Secret and a systemd credential already do). A file that is written in place can be seen half written; the library then reads it again up to three times, but a file that stays damaged makes the login fail.

A key file that holds two keys (for a rekey with your own key) must be written the way the tools write it: the five bytes `KSK2` and a line feed, then JSON `{"current":2,"keys":[{"id":2,"key":"<base64>"},{"id":1,"key":"<base64>"}]}`, at most two keys with different non-zero ids, each key 32 random bytes in standard padded base64. The hook reads white space between the JSON tokens and any order of the members, but refuses escapes (`A`), extra members and white space inside a key ([design section 18](../design/credential-store-040.md)).

The start-up check warns (`secretKeyLocationWarning`) when the key lies beside the sealed files below a path that a file backup of the product carries.

## What you see

`kingres-cli secret list` and `secret show <id>` (and the tab "Stored secrets" of the Security page) show, for every secret: the kind, the owner (the repository or the connection that uses it), the audience, the active and the staged generation, a random version, who changed it and when, when it was last used, and the state on every server: `ok`, `behind`, `missing`, `unreadable`, `bindingMismatch`, `staged` or `unreachable`. **No answer shows a secret, or anything derived from one.** Every answer is `Cache-Control: no-store`. The secrets are written where their owner is made (a backup repository, a transfer connection); the write calls never return the value.

- `secret discard <id>` drops a staged generation that was not activated.
- `secret rekey <server>` moves one server to a new root key (a task). Every server has its own key, so no secret travels and no other server is involved. A crash in the middle leaves both keys and the next run finishes. With a key file that you provide, you supply a file that holds both keys; the task re-seals the files and you drop the old key from the file afterwards.
- `secret confirm-rotated <id> [--server <id>]` clears the reminder of a removed server.

## Rotation, deletion, backup and restore

- **Rotation is two-phase.** The new value is staged on every server of its audience and nothing is used; it is checked against the real system (a probe object in the bucket, a login to the other server); then it is activated, with no restart. A failed check leaves the old value in force. A server that cannot be reached blocks the call and is named. A rotation that a leader change interrupted is finished by the next leader from what the servers report.
- **Deletion** writes a tombstone to every server and removes the files; a server that was down gets the tombstone later and never brings the old file back. A secret that a repository, a connection or a rule still references is not deleted.
- **A backup of KingresDB never contains the store.** Base backups, standby copies and the backups of the system database hold records and no value; a whole-directory file backup of `/var/lib/kingres` is yours and does take the key with the files unless you provide the key from outside.
- **A restored or cloned cluster has no secrets.** Its records say `missing` (the alert `secretMissing`), tasks that need a secret pause with `credential_missing`, and the console says "enter it again" at each owner. There is no export of the store. The one secret that cannot be re-created is the key of an encrypted backup repository: keep the recovery sheet that is shown once when the repository is made.
- **A lost key** is never replaced silently over files that it would make unreadable. The server marks the secrets `unreadable`, moves the old files aside and the leader pushes them again.

## Who pushes

Only the manager leader writes secrets to other servers, and only to the servers of the secret's audience: every server for a backup credential, the servers that host an instance of the map group for the connections of a transfer (the only servers that can become the leader). A server never asks another server for a secret: there is no such call. A server that joins is pushed to before it takes work.

## Pushing to another server (live data transfer)

When a push starts a subscription on another PostgreSQL server, the replication password has to be handed to that server in the connection string of the subscription. On the target it is then in `pg_subscription` (readable by that server's superusers), in its WAL and in its backups, and, unless the target's own settings prevent it, in its log and statistics (a failed `CREATE SUBSCRIPTION` writes its whole statement to the log at the default `log_min_error_statement`). KingresDB narrows this: the statement runs on a connection that does nothing else and is closed at once; a superuser login first switches off statement logging, error-statement logging and activity tracking for that session; the role is short-lived, bound to the address of the target and **rotated automatically after the copy phase**, so the value in a log is dead during the long streaming phase. A login that is not a superuser cannot switch these off: the console reads the target's settings, shows what it found, and **asks for the acknowledgement `target_may_log_password` at every start of a push**, in addition to the acknowledgement that the target is trusted. Nothing is refused, and nothing is silent. (This is the work of phase 24; the store provides the parts.)
