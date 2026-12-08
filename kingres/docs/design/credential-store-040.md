<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# The shared credential store of 0.4.0: design, threat model and independent review

Status: written 2026-12-05 for release 0.4.0 (phases 22, 23, 24, 17); **decided by the owner on 2026-12-05**: the answers to the five questions are recorded in section 14. The ADR is [0067](../adr/0067-one-credential-store-sealed-per-server-and-bound-to-where-a-secret-may-be-sent.md). **Built on 2026-12-06 (branch 040-credstore): section 17 is the record of the build, of the four verifications and of the departures from this text.** The contract revision is written `0.x.0 (taken at merge)` and the migration `NNNN_credstore` (taken at merge).

What is **sourced** (read in the tree or on the branches `p22-impl`, `p23-impl`, `p24-impl` on 2026-12-05) is kept apart from what is a **[Recommendation]** and from what is **[Needs verification]** (a named test settles it), as in [architecture.md](../architecture.md). Section 15 is an independent review of sections 1 to 13; every critical and high finding is answered in the text, and the places that changed are marked "(revised after R-x)".

## 1. The problem in one page

Release 0.4.0 needs KingresDB to keep secrets of other systems and to use them **unattended**, on a leader that can change at any time:

- phase 24: the password (and optional client key and certificate) of the other PostgreSQL server (the source of an incoming transfer, the target of a push), and the password of the per-transfer replication role (which a new leader must be able to put into a subscription again);
- phase 22: the access key, secret key and session token of an object store, and the key of an encrypted repository;
- phase 16 (0.3.1): the LDAP bind password, held out of 0.3.0 by [ADR 0062](../adr/0062-the-stored-ldap-bind-password-is-held-out-of-0-3-0.md) because PostgreSQL wrote the matched `pg_hba.conf` line, password included, to its log.

ADR 0062 is the lesson: **a secret that is safe at rest in the store is lost the moment it is handed to a place that logs it.** So this design is as much about the last metre (how each user takes the secret out) as about the sealed file.

### 1.1 What exists today (sourced)

| Mechanism | Where | Seal | Key | State |
|---|---|---|---|---|
| Anchor credentials | `internal/ledgeranchor/creds.go`, `credsync.go` | AES-256-GCM under PBKDF2 of an operator **passphrase file**; **in clear** without one | the passphrase file | released (0.1), keyed by an `int64` target id |
| Secret store of phase 16 | `internal/secretstore` (`store.go`, `transfer.go`, `tuple.go`, `gate.go`) | AES-256-GCM, HKDF `kingres-secret-v1`, two slots (active, staged), tombstones, generations; the authenticated data holds id, slot kind, generation and the **tuple** (where the password may be sent) | **per-server random key** `store.key`, 0600, directory 0700 outside every instance directory | released in 0.3.0 but **switched off** by one gate (`StoredPasswordAvailable() == false`); holds one `Password` and an LDAP-shaped tuple; no file exists in any install |
| Backup credentials of phase 22 | `internal/backup/credstore` on `p22-impl` | AES-256-GCM, magic `KRC1`, generation | **per-server random key** `<data-dir>/backup/backup.key`; one file per repository `<id>.cred`; holds access key, secret key, session token, shared key or public key | unreleased; a **second** store, written because the shared one was assumed to be built by phase 22 |
| Live transfer of phase 24 | `internal/transferconn`, `internal/livetransfer` on `p24-impl` | none yet: `noSecretStore`, `transferconn.NoStore`; the design (R4) names "the shared credential store" and, as a **condition**, a passphrase file on every server (the anchor store's seal) | n/a | unreleased; a transfer cannot start: `liveFactory` answers "needs the shared credential store" |
| Phase 23 (clone, snapshot) | `clonesnap` | stores no external secret; the cluster secret (`kingres.cluster_secret`) is a row inside each database and is rotated in a clone (`rotate_secret`, N4) | n/a | unreleased |
| Other keys, out of scope | CA key (`pki`), ledger signing keys (`ledgerkeys`, own passphrase), `transfer.key` (staging, phase 14), `cluster_secret` | each its own | each its own | released |

So three stores of three designs exist or are about to, and phase 24's R4 contradicts phase 16's (passphrase file required vs. per-server key always). The store has no consumer in 0.3.0 and the first user of its first file format was held out, so the format can still be corrected before anything depends on it (a v1 file can exist only after 0.3.1; section 6.6 keeps it readable).

Facts about PostgreSQL and the instances that the design relies on (sourced from this tree):

- Every instance KingresDB renders sets `log_statement = none`, `log_min_error_statement = panic`, `log_min_duration_statement = -1`, `log_parameter_max_length = 0` and `log_parameter_max_length_on_error = 0` (`internal/instance/render.go`, "CP-03"), and these are managed settings an administrator cannot change. **The cluster's own logs do not carry statement text. A server that is not ours (the source or the target of a transfer) is not so configured.**
- `auth.c` calls `ldap_password_hook(port->hba->ldapbindpasswd)` for the initial bind of search-and-bind and passes the result to `ldap_simple_bind_s`; an empty string there is an unauthenticated bind. The failed-login DETAIL prints the matched `pg_hba.conf` line (ADR 0062).
- libpq here has `require_auth` (`PGREQUIREAUTH`) and `scram_client_key` (`fe-connect.c`).
- `kingresd` runs `hardenProcess()` (no core dump, not dumpable) and its unit sets `LimitCORE=0`, `NoNewPrivileges`, `ProtectSystem=strict`, `ReadWritePaths=/var/lib/kingres`, `PrivateTmp`; `kingresd` and the PostgreSQL instances it starts run as the **same OS user** `kingres`.
- `internal/pgconninfo` is the one place that builds a libpq key/value string (it allows the keyword `password`); `TestNoConnectionStringsAssembledElsewhere` enforces it.
- On `p24-impl`, `SessionHardening` (`livetransfer/outtarget.go`) sets `log_statement = 'none'` and `log_min_duration_statement = -1` before a statement that carries the replication password, and only a superuser can set them.

## 2. Decisions of this design

| # | Decision | Section |
|---|---|---|
| D1 | **One store for every secret KingresDB keeps for another system: `internal/secretstore`, v2 format.** The credential store of phase 22 is replaced by it before 0.4.0 (its tests and semantics move over); phase 24 uses it; phase 16's LDAP bind password (0.3.1) uses it. The anchor store and the other keys of section 1.1 are not migrated in 0.4.0 (Q2). | 4, 6, 13 |
| D2 | **The root key is per server and is never sent anywhere.** Each server seals every secret it receives under its own key. A key is a file (default) or is provided from outside through a setting (Q1). | 5 |
| D3 | **A secret is bound, in its authenticated data, to what it may be sent to** (the "binding": host, port, database, user, TLS mode and CA digest for a connection; endpoint, region and bucket for an object store). The user checks the binding **at every use, from the file**, never from the system database alone. | 6.3 |
| D4 | **Only the manager leader writes secrets to other servers, and only to servers of the secret's audience** (`all` or `mapgroup`). A follower never asks another server for a secret; the leader pushes. (revised after R-C1, R-H5) | 7 |
| D5 | **Rotation is two-phase for every kind** (stage, check against the real system, activate), by the same generation rules; **deletion is a tombstone**, refused while an owner record references the secret. | 8 |
| D6 | **No secret in any backup the product makes, in the system database, a task input, an audit entry, a response, a log, a command line, an environment variable or a connection string that is formatted** (the "last metre" rules of section 11). A canary test proves it for every user (section 12). | 9, 10, 11, 12 |
| D7 | **No operation returns a secret.** The one exception that exists in the design of phase 22 (the recovery sheet of a repository key, shown once at the creation) is kept, listed and bounded (9.2). | 9 |
| D8 | **A restored or cloned cluster has no secrets.** Its records say `missing` and every task that needs one pauses with `credential_missing`. No export of the store is offered in 0.4.0 (Q3). | 8.3 |
| D9 | **Every kind has its own gate** (`KindAvailable(kind)`), so that phases 22 and 24 do not wait for, and do not reopen, the LDAP gate of ADR 0062. | 6.5 |

## 3. Who can see what: the threat model

Assets: a secret value, the root key of a server, the sealed files, and the binding (a redirected secret is a disclosed secret).

| Reader | Can read a secret? | What the design does | What it cannot do |
|---|---|---|---|
| `kingres_readonly`, `kingres_ops` (cluster roles) | No: no operation returns a value; they read status (kind, owner, generation, per-server state, last change, last use) | 9 | |
| `kingres_admin` | Can **write** and delete; cannot read back | write-only calls; every change audited | An administrator who enters a secret knows it; a malicious administrator can point a secret at a new binding only by entering a new secret (D3) |
| A remote attacker with a stolen console session | As `kingres_admin`: write, delete, start a transfer to a host of their choice | the binding means a stored password cannot be sent to another host: a new host needs the password typed again; `trusted_target` acknowledgement; audit | cannot read |
| A PostgreSQL **superuser** (or a member of `pg_read_server_files` / `pg_execute_server_program`) | **Yes**: the instances run as the OS user that owns the store, so `pg_read_binary_file`, `COPY ... PROGRAM` and untrusted-language functions read `store.key` and the sealed files | alert `secretReadableByDbRole` (6.7), the roles KingresDB creates never hold those rights, guide says it plainly | **not defended** while the instances and the control plane share an OS user. This is the same bound as the CA key and the ledger signing keys; separating the users is not planned (Q1 gives external key custody, which helps only when the key is not on the host) |
| Another OS user on the host | No: directory 0700, files 0600, owner `kingres` | umask 077 for the process; checked at start and refused if wider | root can read everything |
| root on the host | Yes | external key custody (Q1 B/C) keeps the key off the disk but root can read the process | not defended |
| A copy of the data directory, a base backup, a standby copy, a VM snapshot of the data volume | No: the store is outside every instance directory and the base backup excludes it; **a file-level backup of all of `/var/lib/kingres` takes the key with the files** | the key may live outside `/var/lib/kingres` (Q1 B); a start-up check warns when key and files share a path that the product's own backup would include; the guide says so (revised after R-H1) | with the default `file` provider, a whole-directory file backup is a disclosure |
| A backup of the system database, or a restored system database | No: it holds ids, kinds, generations, bindings' digests and random version tokens, never a value or a value-derived number | 6.4, 8.3 | |
| Logs: kingresd, PostgreSQL of the cluster, systemd journal | No (rules of section 11); a canary test searches them after every flow, including failed flows | typed secrets print as a placeholder in every format; statement text never logged by the instances; error text of other systems is mapped, never copied | the log of **another** server (a push target) is outside our control: 11.4 |
| `pg_stat_activity`, `pg_stat_statements`, `pg_stat_ssl` | No on the cluster: nothing of ours puts a secret in a statement or in `application_name`. **Yes on a push target**, for a moment, see 11.4 | the statement that carries the replication password runs on a connection that is closed straight after, never pooled | the target's own monitoring |
| Process arguments (`ps`, `/proc/<pid>/cmdline`) and environment (`/proc/<pid>/environ`) | No: no secret in an argument or an environment variable of any process we start (D6) | static check and runtime scan (12) | |
| Core dumps, swap | Not by default: `LimitCORE=0`, `PR_SET_DUMPABLE=0` in `kingresd`; the PostgreSQL children inherit the zero core limit from the unit | the guide recommends encrypted swap; secrets are held as byte slices and cleared after use where Go allows | a Go string cannot be wiped (R-L2) |
| A compromised cluster member (a server whose certificate is valid) | Every secret of the audiences it belongs to (it has the files and the key) | audiences keep transfer secrets on the map-group servers only; the member cannot **write** secrets to others (D4); revocation of the certificate, `remove_node` and rotation (8.2) | one member of an audience is that audience's secrets |
| A server that was removed | Holds what it held | `remove_node` and `leaveCluster` wipe the store when the server can be reached, and always raise a reminder to rotate each secret it held (8.2) | the external system still accepts the old secret until the administrator rotates it |
| The network between servers | No: mutual TLS, secrets only in the body of a leader-to-server call | 7 | |
| The network to the other server (source or target) | The secret is used inside a TLS session with `verify-full` or `verify-ca` and SCRAM; `require_auth` is set where the client supports it | 11 | |

## 4. What the store holds

Every secret is one record of a **kind**. A kind fixes the fields, the binding, the audience, who writes it, what checks it before activation, and who uses it.

| Kind | Fields (all write-only) | Binding (authenticated with the file) | Audience | Written by | Used by |
|---|---|---|---|---|---|
| `ldap.bind` (0.3.1) | `password` | scheme, servers, port, `startTls`, `bindDn`, `baseDn` (phase 16 4.3a A.2, unchanged) | `all` | `setLdapBindSecret` | PostgreSQL backend through the preload hook (11.6) |
| `backup.s3` (phase 22) | `accessKeyId`, `secretAccessKey`, optional `sessionToken` | endpoint (scheme, host, port), region, bucket, path style, CA digest | `all` | `setBackupRepositoryCredentials` | the archive helper (run by the PostgreSQL archiver), the backup and restore tasks (11.1) |
| `backup.repokey` (phase 22) | `sharedKey` (mode `shared-key`) or `publicKey` (mode `public-key`); a private key is **never** stored | repository id, key id, encryption mode | `all` | created by the leader at `createBackupRepository` | the helper and the restore tasks (11.2) |
| `transfer.connection` (phase 24) | `password`, `clientKey`, `clientCertificate`, `rootCertificate` | purpose (`source`/`target`), host, port, database, user, `sslmode`, root certificate digest | `mapgroup` | `createTransferConnection`, `updateTransferConnection` | the manager leader: the incoming applier, `pg_dump`, the push (11.3, 11.4) |
| `transfer.role` (phase 24) | `password` of `kingres_xfer_<id>` | transfer id, role name, the host list of the groups, `sslmode`, cluster root digest | `mapgroup` | generated by the leader at the start of a push | the leader, for `CREATE`/`ALTER SUBSCRIPTION ... CONNECTION` (11.5) |

Not in the store (and why): the **private key of a public-key repository** (the administrator holds it, phase 22 B-e), a transfer's one-time passwords (pull, later), the cluster's CA key and the ledger keys (own mechanisms), `kingres.cluster_secret` (inside the database by design, phase 23 R15), the Kerberos keytab (a file placed by root, phase 16 Q7), the SCRAM verifiers of roles (PostgreSQL's own).

Records: one table of the system database, `kingres_cp.secret_ref` (migration `NNNN_credstore`): `secret_id`, `kind`, `owner_kind`, `owner_id` (the repository, connection or rule that references it), `audience`, `active_generation`, `staged_generation`, `binding_digest` (SHA-256 of the canonical binding), `version_token` (a **random** 128-bit value made at each write, never derived from the secret), `updated_at`, `updated_by`. **No value, no sealed value and no number derived from a value is in it** (revised after R-M1: the "short salted fingerprint" of the phase 22 draft is dropped; equality of two servers' files is shown by comparing generation and version token, which is what the fingerprint was for).

## 5. The root key

### 5.1 Where it lives

One key per server, 32 random bytes from the operating system, made by the server the first time it receives a secret (or at the first start with a store enabled). **It is never sent to another server and never stored in the system database.** The default provider is the file of `internal/secretstore` today: `/var/lib/kingres/secrets/store.key`, mode 0600, owner `kingres`, directory 0700, created with `O_EXCL`, fsynced with its directory, outside every instance directory, the standby sync and the backups the product makes.

**Providers [Recommendation, Q1 B]:** the setting `secrets.keyFile` (config file only, never a flag or environment value) names the file that holds the key, so that the key can be provided from outside the data directory:

- default (unset): `/var/lib/kingres/secrets/store.key`, made if missing and no sealed file exists;
- a path: the file must exist, be 0600 and owned by `kingres` (a root-owned 0640 with group `kingres` is accepted for systemd credentials); it is **never made** by `kingresd`. A missing file means every secret is `unreadable` on that server and tasks pause with `credential_missing`; nothing is regenerated. This covers a systemd credential (`LoadCredentialEncrypted=`, host-key or TPM2 bound, which then lives on a memory file system under `$CREDENTIALS_DIRECTORY`), a Kubernetes Secret mounted as a file (the chart and operator of phase 21 get a field for it), a file on a separate encrypted volume, and a Vault agent's rendered file.

A built-in client of a key manager (KMS, Vault transit) is **not** in 0.4.0 (Q1 C): the provider interface (`Provide() ([]byte, error)`) is the seam where it would go.

What the key protects, said plainly (also in the guide and the console): with the default provider the key is on the same disk as the sealed files, so the sealing protects **a copy of the files** (a base backup, a support bundle, a copy of the system database, a stolen disk image taken without the key), not a person who can read both files as the service user, and not a whole-directory file backup. A provider outside `/var/lib/kingres` protects the whole-directory backup and the stolen disk too, and nothing more against root or a superuser of PostgreSQL.

### 5.2 Which key opens which file

The AEAD key of a file is `HKDF-SHA256(rootKey, salt = none, info = "kingres-secret-v2" || kind || id)`, so a compromise of one derived key (say, a bug that exposes one file's key) does not open another kind, and the kind and id are authenticated twice.

### 5.3 Rotating the root key of a server (R-M9)

`kingresd secrets rekey` (a task on one server at a time, `secret.rekey`): the keyring file `store.key` holds up to two keys, each with a key id; every sealed file records the key id in its header and in its authenticated data. Rekey (1) writes the new key as the second entry (fsync, directory fsync), (2) re-seals each file under the new key with a temp file and a rename, (3) removes the old key from the file when every file carries the new id. A crash in the middle leaves both keys, each file readable under its own id, and the next start finishes. With an external provider the administrator supplies the new key file with both keys and the same steps run. Because every server has its own key, a rekey needs no coordination.

### 5.4 Key lost or unreadable

Unchanged from phase 16 (4.3a A.1): the key is **never regenerated silently over existing files**; a missing key beside sealed files, or a file that does not open, marks the secret `unreadable` on that server; the server reports itself stale, the leader pushes the secret again (section 7.4), and the old files are moved aside to a name that the cleanup removes. A server with no files makes its own key.

## 6. The sealed file

### 6.1 Layout

`secrets/<id>.active.sealed` and `secrets/<id>.staged.sealed`, `<id>` of letters, digits, `-`, `_`, at most 64 characters. The render of any consumer uses the **active slot only**. Each slot: header (magic `KSC2`, version, key id), then AES-256-GCM (fresh 96-bit nonce per write) over a document of fields. The authenticated data is `kingres-secret-v2 NUL id NUL kind NUL slot NUL generation NUL key id NUL binding` (canonical, length-prefixed). The slot name is authenticated, so a staged file copied to the active name does not open; promotion is a re-seal, not a rename (phase 16 4.3a A.1, N1, P4).

Writes, locks, temp files and cleanup are those of phase 16 4.3a A.1 and A.5 (`O_EXCL` temp file, mode 0600, fsync, rename, directory fsync, one lock, a stale temp file removed first and at every start) and are not repeated.

### 6.2 Fields

A document is a map `name -> bytes` whose names are fixed by the kind (section 4). Unknown fields are refused. Every value type of the Go package prints as a placeholder in every format (`String`, `GoString`, `Format`, `MarshalText`, `MarshalJSON`), as `secretstore.Password` and the phase 22 `Credentials` do; `fmt.Sprintf("%v")` of a request that holds one prints `[redacted]`.

### 6.3 The binding is enforced at every use (revised after R-H2)

The binding of a kind is stored in the authenticated data. **The user compares the binding of the file it opens with the binding of what it is about to do, at the moment of use, on the server that uses it**, and refuses on a mismatch (`binding_mismatch`, a critical alert `secretBindingMismatch` naming the server and the secret). Concretely: the archive helper compares its repository's endpoint and bucket with the file's; the transfer code compares host, port, database, user and `sslmode` of the connection row with the file's; the LDAP hook compares nothing (it gets only a token; the render has compared, 4.3a A.2). A row of the system database edited by someone who can write the database cannot turn a stored password into one sent to another host: that needs a new write of the secret by an administrator.

A binding never changes on an existing id: a changed binding is a new id and a new secret (phase 16 4.3a A.2, N2); the owner record (repository, connection) names the new id. This is more strict than phase 24 R4 ("the id of the file and a digest"), which would let the connection row be edited and the old secret follow it.

### 6.4 What the system database knows

Section 4: ids, kinds, generations, the digest of the binding, a random version token. A restore of the system database cannot disclose a secret and cannot make one valid (a record whose files do not exist is `missing`).

### 6.5 Gates

`secretstore.StoredPasswordAvailable()` (the LDAP gate of ADR 0062) stays what it is and is renamed in 0.3.1 when the hook ships. 0.4.0 adds `secretstore.KindAvailable(kind)` with one value per kind, so the kinds of phases 22 and 24 open with their phases and the LDAP kind with its fix. A kind that is not available answers 422 `unsupported_operation` at its own write call.

### 6.6 The v1 file of phase 16

A v1 file (`v: 1`, kind absent, one `Password`, the LDAP tuple) can exist after 0.3.1. The v2 reader opens it as kind `ldap.bind`; the first write of that secret after the upgrade writes v2; a test holds a v1 fixture made by the 0.3.x code. Nothing in 0.3.x changes.

### 6.7 What the store checks about its own surroundings

At start and every hour on every server: the directory is 0700 and owned by the service user; no file is wider than 0600; the key provider is readable; no sealed file is a symlink; no `*.tmp` is older than a minute; and **no database role other than the service roles is superuser or a member of `pg_read_server_files` or `pg_execute_server_program`** (the alert `secretReadableByDbRole`, warning, names the role; the roles KingresDB makes never get them; a superuser the administrator made on purpose is listed, not refused, because KingresDB does not forbid superusers).

## 7. How a secret reaches the server that needs it

### 7.1 Entry

A secret enters in the body of one write-only call over TLS (console, `kingres-cli` from a file or a terminal prompt, never a flag value, REST). The body is not logged (the problem and audit code of phase 14, DXR-03). A request that lands on a follower is forwarded to the leader over the internal mutual-TLS API and **the forward path does not log the body** (R-M3; a test). The leader holds it in memory for the call only, as a typed value that prints as a placeholder.

### 7.2 Distribution (revised after R-C1, R-H5)

1. The leader takes the next generation under its own lock (subject exclusion `secret:<id>`, phase 16 4.3a A.3 (c)), checks the **owner record** that is to reference it (the repository, connection or rule, with its binding), and seals the secret locally into the **staged** slot.
2. It calls `POST /secrets/put` on each server of the audience, over the internal mutual-TLS API. **The server accepts the call only if** (a) the caller's certificate is a member's, (b) the caller proves it is the **current manager leader** with the proof the other leader-only internal calls use (`fwdproof`/`fence`, lease epoch; **[Needs verification]** V-S1 which of the two the existing code gives to a body that carries a secret), (c) the generation is above its own and within the bounded jump (phase 16 4.3a A.1), (d) the binding in the body equals the binding the owner record carries when the system database is reachable, and (e) the kind is available. Any other member's call is 403.
3. The server seals under its own key into its staged slot and answers with its generation and version token. No other server learns the value from it.
4. Activation (promotion of the staged slot) is the step of section 8.1.

A server **never** asks another server for a secret. There is no `get` that a follower can call. (R-H5: the catch-up of phase 16 4.3 requirement 3, "fetch by generation from a holder", is replaced by a push; a joining server is pushed to before it takes work.)

### 7.3 Audience

`all`: every server of the cluster. `mapgroup`: the servers that host an instance of the map group (the ones that can become the manager leader; the connection and the replication password of a transfer are used only by the leader). A server that joins the audience (a new standby of the map group) is pushed to before it is eligible; a server that leaves it has the file removed by the leader at the next reconcile. The report of the holders carries, per secret, the generation, the version token and `readable`; it carries no value.

### 7.4 Reconcile and catch-up

The leader's reconcile (at start, on membership change, every minute) compares each server's report with the record. A server that is behind, missing or `unreadable` is pushed the **active** and the **staged** slot. A server that holds a staged slot whose generation the record calls active promotes it by itself (phase 16 4.3a A.3 (f)). A stale server that is promoted to leader renders `reject` or pauses the task with `credential_missing`; it never uses an older generation than the record says when the record is reachable, and it uses its own active slot when the record is not (a failover never waits for this).

### 7.5 Join and removal

`join`: the new server makes its key, receives its audience's secrets by push, and is not eligible for work until its report is level. `remove_node` and `leaveCluster`: see 8.2.

## 8. Rotation, deletion, backup and restore

### 8.1 Rotation (every kind)

1. **Stage**: write the new value to the staged slot of every server of the audience; nothing is used yet; a server that cannot be reached blocks and is named.
2. **Check**, by the kind, from the leader, with the **new** value in memory: `backup.s3`: a write-and-delete of a probe object and a list, the real calls, over the bound endpoint; `transfer.connection`: the connection test of phase 24 (login, rights, version); `ldap.bind`: the administrator changes the directory first (the two-account route, phase 16 A.3). A failed check leaves the old value in force and the staged one in place (the administrator can try again or discard).
3. **Activate**: promote on every server (a call with the generation, 409 if any server holds another staged generation), then record the activated generation, then let users read it. A consumer that reads the file at each use (the archive helper, the transfer code) uses the new value at its next use without a reload; the LDAP hook reads per login. **No restart and no reload is needed for any 0.4.0 kind.**
4. The old value is gone from every server when its slot is replaced; the old key at the external system is the administrator's to revoke, and the console says so (and for `backup.s3` it says that the old key should be deleted at the provider).

A rotation interrupted by a leader change is completed by the next leader from the servers' reports, never from the old leader's memory (phase 16 4.3a N3).

### 8.2 Deletion, and a removed server

`deleteSecret`-style calls belong to the owner (delete a repository, delete a connection); each is **refused while an owner record references the secret** and, for a connection, while an object of a transfer is `left` on the target (phase 24 section 12). Deletion writes a **tombstone generation** to every server and removes the sealed files; a server that was down gets the tombstone by generation and never brings the old file back; tombstones are kept for ever (they hold an id and a number). The call shows the servers that still hold the secret. A file is unlinked, not overwritten: on a copy-on-write or journalling file system, or on flash, the bytes may stay on the device (R-L3; the guide says to use a volume that is encrypted at rest for `/var/lib/kingres`).

`remove_node` and `leaveCluster` (revised after R-M5): when the server can be reached, the leader tells it to remove its store (files and key), then the removal task records one alert per secret the server held, `secretRotationDue` (subject `secret:<id>|server:<id>`, warning), which stays until the administrator confirms that the secret was changed at the external system (the pattern of `ldapBindPasswordChangeDue`, phase 16 A.5). When the server cannot be reached the same alerts are raised, and the task result says the files may still exist there. **The reminder is not the control; the rotation is.**

### 8.3 Backup, restore and disaster recovery

- **What a backup of KingresDB contains.** Base backups and standby copies: none of the store (outside the instance directories; a test lists the files of each and finds nothing under the secrets path). Backups of phase 22 (`pg_basebackup`-style and the archive): none; the sealed files and the key are **not** in the repository (phase 22 section 10.5 lists the control files it takes and takes the sealed credential files and `backup.key` "not at all"; the secrets directory is not on that list and a test keeps it off). The system database backup: records, no values.
- **A restored cluster** (new machines, or the same machines with the store gone) has records and no files: every secret is `missing` (alert `secretMissing`, subject `secret:<id>`), tasks that need one pause with `credential_missing`, the console shows "enter it again" on each owner (repository, connection). **A restored system database never makes a secret valid.** A restore of an older system database over a newer one finds files with a generation above the record's: the files win for use (they are authenticated), and the record is brought up by the leader's reconcile.
- **A restored cluster without the key** cannot open any sealed file it was given: the files that were copied there (a whole-directory copy without the key) answer `unreadable`, and the server treats them as missing, moving them aside. Nothing is guessed or regenerated.
- **Repository keys are the exception that hurts** (`backup.repokey`, `shared-key`): the value cannot be re-created, and an encrypted repository is unreadable without it. Phase 22 already handles it with the **recovery sheet** shown once at the creation and a check that the administrator kept it (`keySheetUnchecked`); that is the backup of this one secret, kept by the administrator outside the cluster. Restoring a cluster from an encrypted repository asks for the sheet (phase 22 13.2). Nothing else needs an escrow, because each of the others can be re-created at its owner (a new access key at the object store, a new login at the other server, a new password at the directory).
- **No export of the store** in 0.4.0 (Q3).

## 9. Audit, REST, console and CLI

### 9.1 Audit

New actions of the closed audit enum, each with the secret id, kind, owner, generation, servers, actor and result codes, and **never a value, a derived number, or a host name beyond the owner's saved name**: `secret.stage`, `secret.activate`, `secret.discard`, `secret.delete`, `secret.rekey`, `secret.use` (see below), and the events `secret.unreadable`, `secret.bindingMismatch`, `secret.pushRefused` (a call refused by 7.2, with the caller). **Use** is audited **per task**, not per call: the start of a transfer, a repository test, a backup or restore task each write one `secret.use` entry with the task id and the secret ids it opened; the archive helper's many calls are a counter (`kingres_secret_uses_total{kind}`) and a `lastUsedAt` on the record, not an audit row (R-M4).

### 9.2 REST (contract `0.x.0`, taken at merge)

There is **no generic write operation**: each owner keeps its own write-only call (`setBackupRepositoryCredentials`, `createTransferConnection`/`updateTransferConnection`, `setLdapBindSecret`), so that the owner record and the binding are checked by the code that understands them. Added:

| Operation | Role | |
|---|---|---|
| `listSecrets` `GET /secrets` | `kingres_ops` | records: id, kind, owner, audience, active/staged generation, per-server state (`ok`, `behind`, `missing`, `unreadable`, `bindingMismatch`), last change and by whom, last use. **No value, no digest of any value.** |
| `getSecret` `GET /secrets/{id}` | `kingres_ops` | one record |
| `discardStagedSecret` `DELETE /secrets/{id}/staged` | `kingres_admin` | drops a staged generation that was not activated |
| `rekeyServerStore` `POST /servers/{id}/secret-store/rekey` | `kingres_admin` | 202 task (5.3) |

Rules: a response never has a field whose name is `password`, `secret*`, `*key` (other than `keyId`), `token`, `credential*` with a value (a generated contract test walks every response schema and every recorded response of the integration tests; `hasPassword: true` is a boolean); `Cache-Control: no-store` on every operation of the list above and on the write calls. **The one exception** (D7) is the recovery sheet of a `shared-key` repository in the answer of `createBackupRepository`, once, `no-store`, never in a task, log or audit row, printed by the CLI to the terminal only (not to a pipe without `--print-secret-to-stdout`), with the acknowledgement that it was saved. Every change of this surface also changes `kingres-cli` (`kingres-cli secrets list|get|discard|rekey`), its tests and docs.

### 9.3 Console

Secret inputs are `type=password`, `autocomplete="new-password"`, `spellcheck=false`; the value is held in a ref that is cleared on submit and on unmount, **not** in the store, the query cache, the URL, `localStorage` or an error message; no secret is in a React key or a test id; the page that lists secrets shows state only. A test drives every secret form and then inspects the DOM, the stores and browser storage for the canary. The console says, before a secret is saved, what protects it and what does not (5.1).

### 9.4 Alerts and metrics

New: `secretMissing`, `secretBehind`, `secretUnreadable`, `secretBindingMismatch` (critical), `secretReadableByDbRole`, `secretRotationDue`, `secretKeyLocationWarning` (5.1). Metrics: `kingres_secret_state{kind,state}`, `kingres_secret_uses_total{kind}`, `kingres_secret_push_seconds`. Alert text names ids and servers, never a value.

## 10. Where each secret may be written, in one table

| Place | Sealed value | Plain value | Binding | Id/generation |
|---|---|---|---|---|
| `secrets/*.sealed`, `secrets/store.key` | yes | no | yes (authenticated) | yes |
| System database | no | no | digest only | yes |
| Task input, task result, step output | no | no | no | id only |
| Audit log | no | no | no | id, kind, generation |
| REST responses | no | no (one exception, 9.2) | no | yes |
| kingresd and PostgreSQL logs | no | no | no | ids |
| Process arguments and environment of any child | no | no | no | no |
| Instance directory, base backup, standby copy, repository | no | no | no | no |
| PostgreSQL catalogs of the cluster | no | no | no | no |
| `pg_subscription` of a **push target** | no | **the replication password, by design** (11.5) | | |
| A password file of mode 0600 on a memory file system, for the life of one child (`pg_dump`) | no | **yes, until the child exits** (11.3) | | |
| `pg_hba.conf` | no | no (a token `kst1:<id>` for LDAP, 11.6) | | |

## 11. The last metre: how each user takes the secret out

General rules for every user:

- **G1.** The value reaches the process that needs it in memory, from an **open of the sealed file in that process or in the leader**; it never travels in an argument, an environment variable, a URL, a query string, a task input or a log field.
- **G2.** A libpq-style connection is made from a struct: `pgconn.ParseConfig` is called with a string that holds **no password**, and `Config.Password` is then set. A connection string that holds a password is built in exactly one place, `pgconninfo.Format`, only where PostgreSQL itself needs a string (the subscription of a push) and the string is passed to nothing else. `TestNoConnectionStringsAssembledElsewhere` gains a rule: the keyword `password` is formatted only in the allow-listed files.
- **G3.** Every error that can contain text of another system passes the mapping of phase 14 DXR-03: SQLSTATE and a fixed sentence; the text of the other server is never copied into a task, a problem, the audit or a log. The Go libraries' errors (`pgconn`, the S3 client, `crypto/tls`) are wrapped, not printed with `%v` of a request or a config.
- **G4.** A child process that needs a password gets it through a **0600 file on a memory file system** that `kingresd` owns (`RuntimeDirectory=kingres`, mode 0700), named by a path in the environment (`PGPASSFILE`), unlinked as soon as the child has connected or exited, and swept at start (R-M2). **[Needs verification]** V-S2: that `PGPASSFILE` may name a pipe or `/dev/fd/N` on libpq 15 to 19 (it would remove the file); until proven the file is used.
- **G5.** A connection that ran a statement that carried a secret is **closed at once and never pooled or reused**.
- **G6.** A hook or helper that cannot open its secret **fails closed**: the login or the archive push fails; it never continues with an empty or default value.

### 11.1 Phase 22: object-store credentials, the archive helper (`backup.s3`)

Path: the administrator's call reaches the leader (7.1), is distributed (7.2) and sealed on each server. PostgreSQL's archiver runs `archive_command`, which starts `kingres-backup push %p %f --state <path>`. The command line holds the two PostgreSQL placeholders and a path to a **state file that holds the repository's configuration and no secret** (a test greps it). The helper (a process of the service user, a child of the archiver) opens `secrets/<id>.active.sealed` with the key of its server (G1), compares the binding with its state file's endpoint and bucket (6.3), signs the request with SigV4 in process (no credential discovery, phase 22 K14) and sends it over TLS. Where the secret is **not**: `archive_command` text (visible in `pg_settings`, `postgresql.auto.conf`, and the DETAIL of "archive command failed", which prints the command), the environment, the log. The helper's stderr goes to the PostgreSQL log; **it prints only a code and a fixed sentence, passes the redaction (`firstLines`, `anchor.Redactor`) and never the response body of the store** (a store's error XML can echo the access key id; the access key id is treated as a secret for logging, only its last four characters may be shown). The restore path (`restore_command`) is the same. The tasks of the leader (`backup.run`, verify, restore) open the file in `kingresd` and use the S3 client in process.

### 11.2 Phase 22: the key of an encrypted repository (`backup.repokey`)

`shared-key`: the helper opens the file and derives each object's key by HKDF (phase 22 17); it is never an argument or an environment variable. **`public-key` (revised after R-H7):** the servers hold the public key only, which is not secret. The **private key** is the administrator's. The draft of phase 22 hands it to a restore command through the **environment variable `KINGRES_BACKUP_PRIVATE_KEY`**; in a restore of an instance that variable would sit in the environment of a process that other processes of the same user can read (`/proc/<pid>/environ`) and that PostgreSQL children inherit. This design replaces it: the restore task reads the key from the administrator's request **in `kingresd` memory**, writes it to a 0600 file on the memory file system (G4) for the life of the restore, passes the path as `--private-key-file`, and removes it when the restore ends or fails (and at start). The key is in no argument, no environment variable, no task input. `restore_command` of a restoring instance carries the path only.

### 11.3 Phase 24: the source of an incoming transfer (`transfer.connection`, purpose `source`)

The leader opens the file (G1), compares the binding with the connection row (6.3), builds the `pgconn.Config` as G2 says (`host` as the checked address from the egress rule, name kept for the certificate; `sslmode` `verify-full` or `verify-ca`; the client certificate from the sealed document), and connects for the replication stream and the copier sessions. `START_REPLICATION` and `CREATE_REPLICATION_SLOT` carry no secret. `pg_dump` for the structure runs from the instance's binary directory with fixed arguments, with `PGPASSFILE` set to a 0600 file on the memory file system (G4), `PGSSLMODE`/`PGSSLROOTCERT`/`PGSSLCERT` and `PGSSLKEY` as **paths** to files of the same kind (the client key is a secret: the same rule), and **`PGREQUIREAUTH=scram-sha-256` where the source is 16 or later** (the connection test reads the version; a 15 source relies on the binding and `verify-full`). The password is in no argument; the environment holds paths. The source's own logs show a connection and an authentication, never the password (the exchange is SCRAM). On the cluster side the applier's statements are rows of data, not secrets.

### 11.4 Phase 24: the login of a push target (`transfer.connection`, purpose `target`)

The connection to the target is made as 11.3. What it **sends** is the part that is not under our control: the statement `CREATE SUBSCRIPTION ... CONNECTION '...password=<replication password>...'` (11.5). The login's own password is used only for the SCRAM exchange of the session and is not in a statement.

### 11.5 Phase 24: the password of the replication role in a push (`transfer.role`)

On the cluster the password never appears: the leader generates it, computes the **SCRAM verifier** itself (`internal/scram`) and runs `ALTER ROLE kingres_xfer_<id> PASSWORD '<verifier>'` on every primary; the cluster's instances do not log statements (section 1.1), and the verifier is not the password. The leader seals the password as `transfer.role` so a new leader can put it into the subscriptions again.

The password must be handed to the **target** in the connection string of each subscription. This is the residual exposure that the owner accepted (R-P24-1: the target's superusers read `pg_subscription.subconninfo`; the target's WAL and backups carry it). What this design adds, so that the exposure is **only** that and not the target's logs and monitoring as well (revised after R-H3):

1. The statement runs on a **dedicated connection** that does nothing else, opened just before and **closed straight after** (G5), so that `pg_stat_activity.query` of an idle session never shows the last statement.
2. **Before** the statement the session sets, when the login is a superuser (the only logins that can): `log_statement = 'none'`, `log_min_duration_statement = -1`, **`log_min_error_statement = 'panic'`** (the draft set neither this nor the next; with PostgreSQL's default `error`, **a failed `CREATE SUBSCRIPTION` writes the whole statement, password included, to the target's log whatever `log_statement` is**), `track_activities = off`, and, if the extension is loaded, `pg_stat_statements.track = 'none'`; and `log_parameter_max_length_on_error = 0`. A superuser login that cannot set one of them (for example a managed service) is treated as a non-superuser.
3. **For a login that is not a superuser** (the recommended kind): the connection test reads, with `SHOW`, `log_statement`, `log_min_error_statement`, `log_min_duration_statement`, `track_activities`, and whether `pg_stat_statements` is in `shared_preload_libraries`. Because the default `log_min_error_statement` (`error`) makes **any error of the statement** log it, the console says that **the replication password may be written to the target's log and statistics even when its settings look safe**, shows what was read, and requires, **at every start**, the acknowledgement `target_may_log_password` in addition to `trusted_target`. Nothing is refused (the owner decided R-P24-1), but nothing is silent.
4. The role is made to be worth little if it leaks: `VALID UNTIL` (the transfer's life, at most 90 days), `CONNECTION LIMIT`, an `hba` rule admitting only the target's recorded address, `NOLOGIN` and drop at the end, and **an automatic rotation after the copy phase** (new role, `ALTER SUBSCRIPTION ... CONNECTION` through G5, old role dropped) so that the value in the logs from the start is dead for the long streaming phase. This uses `rotateLiveTransferSecret` of phase 24; making it automatic is a change of phase 24 (13).
5. The statement carries `require_auth=scram-sha-256` and `sslmode=verify-full` in the connection string, so the walreceiver of the target does not accept a downgrade to a cleartext password exchange.

**[Needs verification]** V-S3: on targets 16 to 19, that the statements of item 2 are accepted from a superuser session and have the effect claimed (a canary test, with the target's `log_statement = all` and a deliberately failing `CREATE SUBSCRIPTION`).

### 11.6 Phase 16: the LDAP bind password (0.3.1, `ldap.bind`)

The fix named by ADR 0062: `pg_hba.conf` holds `ldapbindpasswd="kst1:<id>"`, **a token that names the secret and is not secret**. A preload library (`kingres_secrets`, loaded by `shared_preload_libraries`; no core patch, the hook is `ldap_password_hook` of `auth.h`) installs the hook. On a login that reaches the initial bind, the hook receives the token, opens `secrets/<id>.active.sealed` with the key (reading the key file at each login; there is no key in the postmaster's memory), checks the binding that the render wrote into the sealed file against the `hba` line it can see, decrypts, and returns the password. **It fails closed (G6, revised after R-H4):** if the token is malformed, the file or key is unreadable, the open fails or the binding differs, the hook raises `ereport(FATAL)` with a fixed message that names the token and no value, so the login is refused. It never returns NULL or an empty string, because `ldap_simple_bind_s` with an empty password is an **unauthenticated bind** (`auth.c`, the code comment: "If none is specified, this turns into an anonymous bind"). The failed-login DETAIL of PostgreSQL prints the matched line, which now holds the token only; `pg_hba_file_rules` shows the token only; a base backup of `pg_hba.conf` carries the token only. The AEAD of the sealed file is implemented in the hook with OpenSSL EVP (AES-256-GCM, HKDF through `EVP_KDF`), which every build of the product has; the format of 6.1 is specified so that the Go and the C readers agree, and a test round-trips files between them. The hook has no logging that prints the password; the returned buffer is `palloc`ed and overwritten by the hook's own reset callback. Phase 16's 0.3.1 work is the owner of this part; this section is the requirement it must meet.

### 11.7 Phase 23: none

Clone and snapshot store no external secret; `rotate_secret` of a clone (N4) works on the in-database cluster secret and returns nothing. A clone **never inherits** a stored secret (they are cluster-level and not copied with a database).

### 11.8 Unchanged and out of scope

Anchor credentials stay as they are (Q2); the connection of the anchor targets keeps its own rules.

## 12. Tests (named, with the canary method)

**The canary harness.** Every test of a flow that uses a secret writes a unique random **canary** as the secret (and as each field), runs the flow **including its failure variants** (wrong password, unreachable server, refused TLS, kill -9 of `kingresd` at each step, a leader change in the middle, a deliberately failing `CREATE SUBSCRIPTION`), and then searches for the canary, its base64 and hex forms, and its URL-encoded form in: every process's `cmdline` and `environ` (sampled throughout, on every user); `kingresd` logs and the journal; every instance's log files; `pg_stat_activity` and `pg_stat_statements` of every instance (sampled throughout); a dump of the system database; the audit log and the task tables; every REST response of the run and the `gather` endpoints; a base backup, a standby copy, a quiesce copy and a phase 22 backup; the support output; the files of the instance directories and the memory file system after the run; the console's DOM, stores and browser storage (a browser test); and, on the fake target of the push tests, the target's log and `pg_stat_activity` with the settings of 11.5 (the one place where the canary of the replication password is **expected**: in `pg_subscription` and nowhere else). A canary found anywhere else fails the test.

| # | Test | Mutant |
|---|---|---|
| T1 | Canary for `backup.s3` through push, fetch, verify and restore, success and each failure | the helper prints a response body |
| T2 | Canary for `backup.repokey`, shared and public mode, including the restore with a private key | the private key in the environment |
| T3 | Canary for `transfer.connection` source: replication, copier, `pg_dump`, a failed login, a kill during `pg_dump` (no pass-file left) | `pg_dump` with the password in an argument |
| T4 | Canary for `transfer.connection` target and `transfer.role`: statements with the session settings, a failing statement, a non-superuser target (the acknowledgement is required), the connection closed after the statement | drop `log_min_error_statement` |
| T5 | Binding: edit the connection row's host, the repository's endpoint, a rule's server list; every use refuses with `binding_mismatch` | skip the comparison in one user |
| T6 | Distribution authority: a put from a non-leader member, a put with a stale epoch, a put whose binding differs from the record, a get from a follower: all refused | accept any member |
| T7 | Audience: a transfer secret is on the map-group servers only, a server that leaves loses it | push to all |
| T8 | Two-phase rotation of each kind, a leader killed between stage and activate, a server down | activate with a server behind |
| T9 | Deletion and tombstone; a server down during the delete does not bring the file back; refused while referenced | |
| T10 | Restore: a restored system database has records and no files (`missing`); a copied sealed file without the key is `unreadable`; no value is in the system database after any flow | |
| T11 | Backups exclude the store: base backup, standby copy, quiesce copy, phase 22 backup | include the directory |
| T12 | v1 fixture of 0.3.x opens as `ldap.bind`; a C reader of the hook and the Go writer round-trip | |
| T13 | LDAP hook fails closed for each broken input (no file, no key, wrong binding, tampered file): the login is refused and the log has no password | return empty |
| T14 | The write-only contract: no response schema or recorded response has a secret-named field with a value; every secret write and read carries `no-store` | |
| T15 | Console and CLI: no value after submit, no flag value for a secret, no secret to a pipe | |
| T16 | Rekey interrupted at each step | |
| T17 | Static: no `exec.Command` with a secret-typed value in `Args` or `Env`; `password` formatted only in allow-listed files | |
| T18 | Surroundings check (6.7): wide mode, symlink, stale temp, a role with `pg_read_server_files` | |

Heavy runs (cluster, S3, a second PostgreSQL) are owed to the release gate and are listed in the plan of each phase.

## 13. Build order and effect on the other phases

1. **Store v2 in `internal/secretstore`** (kinds, binding generalised from the LDAP tuple, key providers, rekey, `secret_ref`, the put/report/promote internal calls with the leader proof, reconcile, audience, alerts): one owner; it comes first because phases 22 and 24 wait for it. Estimated at the size of the phase 16 store plus the generalisation.
2. **Phase 22**: delete `internal/backup/credstore`; its tests become tests of kind `backup.s3`/`backup.repokey` on the shared store; `cred_generation` and the salted fingerprint columns go away (the record holds generation and token); the private key moves from the environment to a file (11.2). The wire type `CredentialsWire` and the task `backup.repository.credentials` (generation, repeatable) stay in shape and call the store.
3. **Phase 24**: `transferconn.NoStore` and `noSecretStore` are replaced by the store; the condition "a passphrase file on every server" (R4, `credential_seal_unavailable`) becomes "every server of the audience reports `readable`"; the binding of 6.3 is added to the connection record; `SessionHardening` gets 11.5's list; the push closes the statement connection; the automatic rotation after the copy phase is added.
4. **Phase 16 (0.3.1)**: the hook of 11.6 and the gate; the 0.3.1 code ships the v1 file; 0.4.0 reads it.
5. **Documents**: the architecture row, the design of phases 22 and 24 (a dated note that points here), the guide (what protects a secret and what does not, the rotation of each kind, the restore), the wiki.

## 14. Questions for the owner

Each has a recommendation. They are the owner's; nothing here is decided until answered.

**Q1. Where may the root key of a server live? (external key management)**
- A. Only the default file `/var/lib/kingres/secrets/store.key`.
- B. **The default file, plus a setting `secrets.keyFile` that names a key file provided from outside** (systemd credentials, a Kubernetes Secret, an encrypted volume, a Vault agent). *[Recommendation]* Cheap, no new dependency, and it fixes the weakest everyday case (a whole-directory file backup carries the key); a key manager can be added behind the same interface later.
- C. B, plus a built-in client of a key manager (AWS KMS, Vault transit, others) in 0.4.0. More code, more dependencies, a new set of credentials to store for the key manager itself.

**Q2. The anchor credentials of the ledger (released, passphrase file or clear)?**
- A. **Leave them as they are in 0.4.0.** *[Recommendation]* A migration touches a released format and the ledger's verifier; no new risk is added by leaving them.
- B. Offer a one-way import into the shared store, optional, later in 0.4.x.
- C. Migrate in 0.4.0.

**Q3. Disaster-recovery export of the store?**
- A. **None: a restored cluster asks for each secret again; the one irreplaceable secret (the repository key) has its recovery sheet.** *[Recommendation]*
- B. An export of all secrets as one file sealed under an administrator's passphrase (a memory-hard KDF) that the administrator keeps; imported by a task. Convenient, and it creates a second copy of every secret that lives outside the cluster's controls.

**Q4. Should a push be refused when the target's own settings would log the replication password (a non-superuser login on a target with `log_statement` of `ddl`, `mod` or `all`, or with `pg_stat_statements`)?**
- A. Warn, and require the acknowledgement `target_may_log_password` at every start (11.5). *[Recommendation]* This is the owner's decision R-P24-1 (trusted target, accepted risk) with the exposure made visible and acknowledged, not silent.
- B. Refuse until the target's administrator changes the settings. Safest, and it will block many real targets (managed services).
- C. Do nothing more than the existing acknowledgement.

**Q5. A superuser of PostgreSQL can read the store, because the instances and the control plane share one OS user.** Accept this bound (as for the CA key and the ledger signing keys) in 0.4.0?
- A. **Accept, say it in the guide and raise `secretReadableByDbRole`.** *[Recommendation]*
- B. Plan a split of users (a separate OS user for the instances) as a later phase, with a design of its own.

**Owner's answers of 2026-12-05 (recorded; they replace the recommendations above as decisions).**

| Q | Answer | What it means for the build |
|---|---|---|
| Q1 | **B** | The default key file plus a setting `secrets.keyFile` that names a key file provided from outside (systemd credentials, a Kubernetes Secret, an encrypted volume, a Vault agent). No KMS or Vault client in 0.4.0; a key manager can be added later behind the same key-provider interface. |
| Q2 | **A** | The anchor credentials of the ledger stay as they are in 0.4.0. Decided by the coordinator as recommended (the owner left it to the coordinator). |
| Q3 | **A** | No export of the store. A restored cluster asks for each secret again; only the repository key of phase 22 has its one-time recovery sheet. |
| Q4 | **A** | Warn, and require the acknowledgement `target_may_log_password` at every start of a push; the replication password is rotated automatically after the copy phase (11.5). |
| Q5 | **A** | The bound is accepted: a PostgreSQL superuser can read the store because the instances and the control plane share one OS user. The guide says so, and the alert `secretReadableByDbRole` is raised. No split of users is planned. |

Status after the answers: the design and [ADR 0067](../adr/0067-one-credential-store-sealed-per-server-and-bound-to-where-a-secret-may-be-sent.md) are decided (ADR accepted). The credential store is **0.4.0 work**: it was not built in 0.3.0, because the stored LDAP password was held out of 0.3.0 (ADR 0062).

## 15. Independent security review of this design

Method: a read of sections 1 to 13 as an attacker and as an operator, against the phase 16 reviews (the early review of 4.3a, the final review of 2026-12-04), ADR 0062 and the code on `p22-impl` and `p24-impl`. Severity: **critical** (one compromised member or one request yields every secret or all data), **high** (a secret reaches a place that readers other than the owner can see, or a binding is bypassed), **medium**, **low**. "Draft" is the first version of this document before the review. **Every critical and high finding below is answered in the text above** (the section is named); the text marked "revised after R-x" is the revision.

### Critical

| ID | Finding | Resolution |
|---|---|---|
| R-C1 | The draft let any server whose certificate is a member's write a secret to other servers (the generation rules of phase 16 only bound the jump). **A compromised follower could put a secret with a binding of its choice, for example an object store of the attacker's, and every server would then archive WAL and base backups to it; with an unencrypted repository that is a copy of the whole database.** The tuple makes a *stored* secret hard to redirect, but not a secret *written by the attacker*. | 7.2: a put is accepted only from the current manager leader with the leader proof (V-S1), only when its binding equals the owner record's, within the bounded jump; any other caller is 403 and audited (`secret.pushRefused`). T6 tests each refusal, with a mutant. For `backup.s3` the repository record that names the endpoint can only be changed by `kingres_admin` through the leader, so the follower's put has nothing to match. Residual (stated): a compromised **leader** is as strong as the administrators; the guide says so. |

### High

| ID | Finding | Resolution |
|---|---|---|
| R-H1 | The key sits beside the files in `/var/lib/kingres`. The common backup of that directory (a file backup, a VM snapshot of the data volume, a rsync of `/var/lib/kingres`) carries both, and the sealing then protects nothing. The draft's boundary ("outside instance directories and the product's backups") hides this. | 5.1: `secrets.keyFile` provider (Q1 B), a start-up warning `secretKeyLocationWarning` when key and files are both below a path that the product's own docs name for backup, and the plain statement in the guide and the console. With the default provider it is **not fixed**, and the document says so. |
| R-H2 | The binding was only in the system database record and in the checks of the writer. **A user that trusted the owner row (the connection's host, the repository's endpoint) could be redirected by anyone who can edit the system database**: the stored password would then go to the new host (a cleartext password request from a server with a valid certificate would even receive it). | 6.3: every user compares the binding in the **authenticated file** with what it is about to do, at each use; a changed binding is a new secret by the administrator; T5 with a mutant. `require_auth=scram-sha-256` is set wherever the client has it (G, 11.3, 11.5); where the Go client lacks it (**[Needs verification]** V-S4: pgx's `require_auth`) the binding and `verify-full` carry the protection. |
| R-H3 | The draft's hardening of the push (phase 24 `SessionHardening`) set `log_statement` and `log_min_duration_statement` only. **A failed `CREATE SUBSCRIPTION` is logged with its full text at the default `log_min_error_statement = error`**, whatever `log_statement` is; `pg_stat_activity` shows the last statement of an idle session; `pg_stat_statements` keeps utility text; and for a non-superuser login none of this can be set. This is the ADR 0062 path again, on the target. | 11.5 items 1 to 5: the statement runs on a dedicated connection that is closed at once; the superuser session also sets `log_min_error_statement`, `track_activities`, `pg_stat_statements.track`; a non-superuser login makes the console read the target's settings and require `target_may_log_password`; the role is short-lived, address-bound and **rotated after the copy phase** so the value in the logs is dead during the long phase; `require_auth` in the string. The owner's R-P24-1 acceptance stands; Q4 asks whether to go further. T4 with a mutant. |
| R-H4 | The LDAP hook (the 0.3.1 fix) could fail by returning NULL or an empty string, which `auth.c` turns into an **unauthenticated bind**. | 11.6 and G6: the hook raises `FATAL` with a fixed message on every failure; T13 for each broken input. |
| R-H5 | The draft kept phase 16's catch-up: a server that is behind **fetches** a secret from a holder. That is an endpoint any member can call to read every secret of the holder, and it ignores audiences. | 7.2 and 7.4: there is no get; the leader pushes; a joining server is pushed to before it is eligible; the report carries state only; audiences (7.3) keep transfer secrets on the map-group servers; T6 and T7. |
| R-H6 | **A PostgreSQL superuser (or a member of `pg_read_server_files` / `pg_execute_server_program`) reads the store**, because the instances run as the OS user that owns it. A design that talks about "sealed" without saying this is misleading. | Not fixable without a split of OS users, which is a different project (Q5 B). Mitigated and stated: threat model row; `secretReadableByDbRole` (6.7); the roles KingresDB creates never hold the rights; external key provider (Q1) keeps the key off the disk only. The accepted bound is the same as for the CA key and the signing keys. Q5 asks the owner to accept it. |
| R-H7 | Phase 22's public-key restore hands the administrator's **private key** to the restore command in the **environment** (`KINGRES_BACKUP_PRIVATE_KEY`): readable through `/proc/<pid>/environ` by the same OS user, inherited by every PostgreSQL child of the restoring instance, visible to untrusted-language functions. | 11.2: the key goes through a 0600 file on a memory file system for the life of the restore, by path; removed at the end and at start; T2 with a mutant. Phase 22's code changes (13). |
| R-H8 | Three stores of three designs (anchor, `secretstore`, phase 22's `credstore`) and phase 24's R4 that requires yet another condition (passphrase file on every server). Every store is a separate chance of a flaw; the weakest sets the cluster's level; and R4's "a passphrase file on every server" **would have been a condition that a default install cannot meet**, so phase 24 could never have started. | D1, 13: one store; phase 22's is deleted; phase 24's condition is replaced by "every server of the audience reports `readable`". The anchor store is not touched (Q2). |

### Medium

| ID | Finding | Resolution |
|---|---|---|
| R-M1 | Phase 22 keeps "a short salted fingerprint" of the secret in the system database. A short hash of a human-chosen secret, with a salt in the same table, is an offline oracle for guesses. | Dropped (section 4): a random version token and the generation show that two servers hold the same write; nothing is derived from a value. |
| R-M2 | The password file of `pg_dump` (phase 24 K20) and the private-key file (11.2) can survive a crash. | G4: a memory file system under `RuntimeDirectory` (mode 0700), unlinked at once, swept at start; T3 kills `kingresd` during `pg_dump`. |
| R-M3 | A secret in a request that a follower forwards to the leader passes the forwarding code, which may log or trace requests. | 7.1: the forward path does not log bodies; a test with a canary on a follower. |
| R-M4 | The draft audited every use: an archive push per segment would flood the audit log and hide real events. | 9.1: one `secret.use` per task; a counter and `lastUsedAt` for the helper. |
| R-M5 | Phase 16 leaves the files on a removed server and relies on a reminder. | 8.2: wipe when reachable, `secretRotationDue` per secret, stays until confirmed. |
| R-M6 | An export (Q3 B) would be a second, portable copy of every secret under a passphrase the administrator chose. | Not in 0.4.0 (D8, Q3 A recommended). |
| R-M7 | Error text of another system (an S3 error body, a target's message) can echo an access key id, a user name or part of a connection string. | G3 and 11.1: fixed sentences; the access key id is treated as a secret for logging; fuzz of error texts against the redactor (extends the DXR-03 test). |
| R-M8 | An older valid sealed file put back over a newer one (a rollback with write access) opens, because the key is the same. | Detected, not prevented: the generation is compared with the record and with the other holders (`secretBehind`); the activation refuses a server behind; stated in the guide, as in phase 16. |
| R-M9 | Rekey (5.3) could leave files under a key that was deleted. | Keyring with two keys and key ids in the headers; the old key is removed only when every file carries the new id; T16. |
| R-M10 | The v2 format could not read the v1 files that 0.3.1 may write. | 6.6 and T12. |
| R-M11 | A secret typed in the console can stay in the browser's state, query cache, error messages or a password manager. | 9.3: refs cleared on submit, `autocomplete="new-password"`, no store, browser test T15. |
| R-M12 | The LDAP gate is one boolean; opening it for phases 22 and 24 would also open the LDAP path before the hook exists. | 6.5: `KindAvailable(kind)`. |
| R-M13 | A first writer that crashes between `O_EXCL` and the write leaves an empty `store.key` for good (found by the gate triage, 2026-12-05 notes). | Part of the store v2 work: write the key to a temp file, fsync, and make it visible with a no-replace link or rename (the way phase 22's key is made; the temp-and-link version of 0.3.0 failed on Windows and was reverted, so the Windows path needs its own no-replace rename), and treat an empty key file as no key when no sealed file exists. T16 adds the crash. Open item of 0.3.1, carried here. |

### Low

| ID | Finding | Resolution |
|---|---|---|
| R-L1 | Secrets in swap. | The guide recommends encrypted swap or none; nothing in code. |
| R-L2 | Go strings cannot be wiped; copies of a secret can stay in the heap. | Byte slices and a typed value where the API allows; cleared after use; the string is converted late. Not a boundary the design claims. |
| R-L3 | Unlinking does not erase on journalling or copy-on-write file systems and flash. | 8.2; the guide recommends an encrypted volume. |
| R-L4 | Secret ids list names (`ldap-bind-dc1`, a repository's id) to a `kingres_ops` reader. | Ids are generated (`s-<random>`), the owner record carries the human name and has its own role rule. |
| R-L5 | Tombstones grow without bound. | Each is an id and a number; kept for ever on purpose (a missing tombstone lets an old file return). |
| R-L6 | A clock step could break `VALID UNTIL` timing of the replication role. | The task checks the target's time at the start and raises the existing expiry alert early. |

### What the review could not settle (Needs verification)

(All four are settled in section 17.3.) V-S1 which leader proof (`fwdproof` or `fence`) fits a body that carries a secret; V-S2 `PGPASSFILE` as a pipe or `/dev/fd`; V-S3 the session settings of 11.5 on targets 16 to 19; V-S4 `require_auth` in the Go client used by `kingresd`. None changes a decision: each has a fallback written beside it.

## 16. Revision record

First draft: the store of phase 16 generalised, the anchor-style push of secrets by generation with the phase 16 catch-up by fetch, phase 22's credential store and the environment variable for the private key as described by their designs, phase 24's `SessionHardening` and R4 as written.

Changed after the review: 4 (no fingerprint), 5.1 (provider and the location warning), 6.3 (binding at every use), 6.5 (per-kind gates), 6.7 (surroundings), 7.2 and 7.4 (leader-only push, no get, leader proof), 7.3 (audiences), 8.2 (wipe and rotation reminders), 11 (rules G1 to G6), 11.2 (private key by file), 11.5 (hardening and acknowledgement, rotation after the copy phase), 11.6 (hook fails closed), 12 (T4, T5, T6, T7, T13 and the canary harness), 13 (phase 22 and 24 changes). Sections 1, 2, 3, 8.1, 8.3, 9 and 10 changed in wording only.

2026-12-05, later the same day: the owner's answers to Q1 to Q5 recorded in section 14 (Q1 B, Q2 A, Q3 A, Q4 A, Q5 A); ADR 0067 accepted and numbered; the notes pointing here added to the designs of phases 22 and 24 and to the integration plan. No design text changed.

## 17. Implementation record (2026-12-06, branch 040-credstore): the store itself

This section records what was built for the first item of 0.4.0, how the four "needs verification" items were settled, and where the build departs from the text above. The numbers were taken at the merge into the 0.4.0 integration branch: contract 0.43.0, migration 0050.

### 17.1 What exists

| Part | Where | What it is |
|---|---|---|
| The local store | `internal/secretstore` (`kinds.go`, `keyring.go`, `v2.go`, `surroundings.go`; `store.go` and `transfer.go` of phase 16 are kept) | Five kinds with typed bindings and fields (`S3Binding`, `RepoKeyBinding`, `ConnectionBinding`, `RoleBinding`, and the LDAP tuple); the redacting `Secret` and `Fields`; the v2 sealed file (17.2); the key ring with the default and the external provider; the no-replace creation of the key (R-M13); `Put`, `OpenActive` (the binding check), `Discard`, `Report`, `Rekey`, `WipeAll`, `CheckSurroundings`; the per-kind gates `KindAvailable` and `SetKindAvailable` |
| The cluster side | `internal/credsvc` | The records (`Record`, `PGRecords`, `MemRecords`); `Local` (what every server runs: the receiver of the leader's calls, and `Open` for a user); `Service` (the leader's `Stage`, `Rotate`, `Activate`, `Discard`, `Delete`, `Reconcile`, `ServerRemoved`, `ConfirmRotated`, `List`, `Get`, `AuditUse`, `CheckRoles`); the owner seam `Owners`, `OwnerRegistry`, `OwnerProvider` |
| The internal API | `internal/internalapi` (the table `Calls`), `internal/membership/credcalls.go` | `POST /secrets/put`, `promote`, `discard`, `delete`, `forget`, `wipe`, `report`, `rekey`: all `LeaderOnly`; there is no call that reads a secret |
| The records | migration `0050_credstore.sql` | the table `kingres_cp.secret_ref` of section 4 |
| REST | contract 0.43.0 | `listSecrets`, `getSecret`, `discardStagedSecret`, `confirmSecretRotated`, `rekeyServerStore`; the task `secret.rekey`; eight alert kinds; the audit actions |
| `kingres-cli` | `secret list`, `secret show`, `secret discard`, `secret confirm-rotated`, `secret rekey` | no flag takes a secret |
| The console | Security, tab "Stored secrets" | state only; no input field; the words of 5.1 |
| The setting | config file key `secrets-key-file` (the setting `secrets.keyFile` of Q1 B) | file only; never a flag or an environment value |

### 17.2 The v2 file, as built

One file per slot, `secrets/<id>.active.sealed` and `.staged.sealed`, the names of phase 16; the first four bytes tell the formats apart. Offsets: magic `KSC2` (4), format version 2 (1), key id (4, big endian), generation (8), length K of the kind (1), the kind (K), length B of the binding (4), the canonical binding (B, not secret), the nonce (12), then AES-256-GCM over the document `{"f": {name: bytes}, "t": version token}`. The key of a file is `HKDF-SHA256(root key, no salt, "kingres-secret-v2" 0x00 kind 0x00 id)`. The authenticated data is the length-prefixed list ("kingres-secret-v2", id, kind, slot, generation, key id, binding), each member as a 4-byte length and the bytes. The id and the slot are those of the file name, so a staged file copied to the active name, or a file copied to another id, does not open. The version token is inside the sealed document, so it is read only with the key. This is the specification that the C reader of the hook of 0.3.1 must follow; `TestV2FileBindsEverything` and `TestDerivedKeysAreSeparate` pin the properties and a fixed v1 fixture of 0.3.x (`testdata/v1-0.3.x`) pins the old reader.

The key file has two forms: 32 raw bytes (the key id 1, the form of 0.3.x and the form that a server makes), and `KSK2` and a line feed followed by a JSON keyring of one or two keys with ids (written by a rekey). A v1 file carries no key id: it is opened by trying each key of the ring, the current one first. A rekey turns every v1 file into a v2 file; until then the phase 16 calls (`Stage`, `Promote`, `Active`, `Export`, `Install`) work on both formats. Those calls still write v1 (the LDAP path is the 0.3.1 work and is not rewired here), and `Promote` keeps the format of the slot it promotes.

### 17.3 The four items that needed verification

- **V-S1 (which leader proof).** Settled by reading `internalapi`: the policy `LeaderOnly` makes a server accept a call only from the server that its catalog names as the manager leader (a follower with a valid certificate gets 403 `not_leader`, `TestCredCallsRefuseEveryMemberButTheLeader`); a fence header, when the call carries one, must be a live run (409 `fenced`). **Revised after the security review of 9732ccdda6 (M1):** every call that writes is in `fenceRequired`. The calls of an owner's task carry the fence of the run; the reconcile loop of the leader, which has no task, carries the term of the scheduler as its fence under a number of its own (`CredReconcileFenceTask`), so a server that has seen a higher term refuses the calls of a leader that was overtaken. The record is also checked: a receiver refuses a push whose binding is not the record's, a push for a secret without a record, and a push or a promotion **when it cannot read the record** (fail closed). The record is written conditionally: `secret_ref` has a `version` that a write must name, so a second writer with a stale record gets `ErrConflict` and cannot overwrite a newer one.
- **V-S2 (`PGPASSFILE` as a pipe or `/dev/fd/N`).** **Refuted.** `fe-connect.c` of libpq refuses a password file that is not a plain file ("WARNING: password file is not a plain file") and one that others can read; `TestVS2PgpassfileMustBeAPlainFile` shows both with the real `psql` of PostgreSQL 18 and 19. The written fallback stands: a 0600 file on a memory file system (G4), unlinked at once. PostgreSQL 15 to 17 have the same check in the same function; not run here.
- **V-S3 (the session settings of 11.5 on the target).** **Confirmed on PostgreSQL 18 and 19** by `TestVS3SessionSettingsKeepTheReplicationPasswordOutOfTheTargetLog`: with `log_statement = 'all'` and `log_min_error_statement = 'error'` a failing `CREATE SUBSCRIPTION` writes the whole statement, password included, to the server log (the baseline of R-H3 is real); a superuser session that first sets `log_statement = 'none'`, `log_min_duration_statement = -1`, `log_min_error_statement = 'panic'`, `track_activities = off` and `log_parameter_max_length_on_error = 0` does not, and its running statement is not shown in `pg_stat_activity`. Targets 16 and 17 are not in this environment and stay **not verified**; the settings exist there with the same names.
- **V-S4 (`require_auth` in the Go client).** The pgx module of `go.mod` has `pgconn.Config.RequireAuth`; `TestVS4RequireAuthInTheGoClient` shows that a SCRAM server is accepted with `scram-sha-256` and refused with `password`, `md5`, `none` and `gss`. The connections of the transfer code set it (phase 24 must).

### 17.4 Where the build departs from the text, and why

1. **No process umask.** 6.7 says "umask 077 for the process". A process umask would also apply to the PostgreSQL instances and every helper that `kingresd` starts and could break files they share. The store makes its own files 0600 and its directory 0700 explicitly, repairs a file that is wider at start (`Local.Start`), and reports a directory or file that is too wide, a symbolic link and a stale temp file as the alert `secretSurroundingsUnsafe` (a kind added to the seven of 9.4).
2. **The setting is a file key.** The config file has flat keys; the setting `secrets.keyFile` is the key `secrets-key-file`, read from the file only (a flag or an environment variable is refused).
3. **A confirmation operation was added** (`confirmSecretRotated`), because "the reminder stays until the administrator confirms" (8.2) needs a call; it is the pattern of `confirmLdapBindPasswordChanged`.
4. **The fence header is required** on every write (17.3, V-S1, after the review).
5. **The states `staged` and `unreachable`** were added to the per-server states of 9.2.
6. **Generation bound.** A server accepts a generation at most 2^20 above the ones it holds (the "bounded jump" of 7.2 (c)).
7. **An external key file and rekey.** The server never changes the file that the administrator provides: a rekey with an external provider needs a key file that already holds both keys, re-seals the files, and leaves dropping the old key from the file to the administrator.
8. **Not rewired.** `ops/ldapsecret*.go` still use the v1 calls and the `/secret/*` internal calls of phase 16 (including `fetch`, which the new design removes). That path stays gated off by ADR 0062; the owner of the 0.3.1 hook moves it onto `Put`, `OpenActive` and the leader push and removes `/secret/fetch`.

### 17.5 What phases 22, 24 and 16 must change (the API they call)

- **All:** register an owner provider (`opsSvc.CredOwners.Register(<owner kind>, provider)`; `credsvc.OwnerProvider`: `Binding` returns the binding the owner record carries, `References` lists the records that reference a secret and, for a connection, a transfer object that is left on the target) and open the gate of the kind in start-up code (`secretstore.SetKindAvailable(kind, true)`). The write call of the owner builds a `credsvc.StageRequest` (`Kind`, `Owner`, `Binding`, `Fields`, `Actor`) and calls `opsSvc.Creds.Stage`, then the check against the real system, then `Activate` (or `Rotate` with a `CheckFunc`); the fields live in memory for that call and are never a task input. A user takes a secret with `Local.Open(id, kind, binding)`, which does the check of 6.3 and counts the use; a task that used secrets calls `Creds.AuditUse` once. A user that is a child process opens the file through `secretstore` in its own process (G1).
- **Phase 22:** delete `internal/backup/credstore`; its tests become tests of `backup.s3` and `backup.repokey` on this store (the binding is `S3Binding` and `RepoKeyBinding`); drop `cred_generation` and the salted fingerprint columns (the record has the generation and the random version); the public-key restore passes the private key through a 0600 file on the memory file system, never the environment (11.2); `createBackupRepository` makes the key of a `shared-key` repository through `Stage` and shows the recovery sheet once.
- **Phase 24:** replace `transferconn.NoStore` and `noSecretStore`; the condition "a passphrase file on every server" becomes "every server of the audience reports `readable`" (`credsvc.View` gives it); the connection record carries the binding (`ConnectionBinding`, `RoleBinding`); the connections use `pgconn.Config.RequireAuth` (V-S4); `SessionHardening` sets the five settings of 11.5 item 2 (V-S3), the statement runs on a dedicated connection that is closed at once, `target_may_log_password` is required at every start of a push to a non-superuser target (Q4), and the replication password is rotated after the copy phase.
- **Phase 16 (0.3.1):** the hook reads `secrets/<id>.active.sealed` as specified in 17.2 and fails closed; the rules and the `/secret/*` calls move onto this store; `ldap.bind` opens with the gate of ADR 0062.

### 17.6 Tests, and what is owed

Run for this record: the unit tests of `secretstore` (the v1 fixture, the tamper tests, the rekey interrupted at each step, the key made by two writers at once), of `credsvc` (a simulated cluster of three or four servers with a network that refuses a caller that is not the leader and a server that is down: stage, activate, rotation, a leader change in the middle of an activation, audience, deletion and tombstone, restore, a removed server, the binding at the use, reconcile, and the canary harness over directories, records, audit events, alerts, reports and views), of `internalapi` (the policy of the calls and the fence, and that no log line of the internal API carries the body of a put or of a forwarded request), of `httpapi` (roles, the answers against the contract, no member named like a secret in any response schema), of `cli`, of `config` and of the console (vitest); PostgreSQL tests on PostgreSQL 18 and 19 (the migration, the records, the roles and map-group queries, V-S2, V-S3, V-S4). T17 is done as two static tests: no function of a file that uses the store both starts a process and takes a value out of a secret (`secretstore/static_test.go`), and the keyword `password` is formatted into a connection string only in the listed files (`pgconninfo_test.go`; the phase that adds a user adds its file to the list). T14 is the walk of every response schema of the contract (`httpapi/credstore_http_test.go`). Mutant checks: the binding comparison, the level check of the activation, the record check of the receiver, the audience, the reference check of the delete, the tombstone check.

**Owed (needs a cluster, a heavy slot, or a phase that is not here):** T1 to T4 (the canary flows of the users: the helper, the restore, `pg_dump`, the push); T5 and T6 at the users, with real servers (a binding edit in the system database, a put from a follower over the real internal API); T7 to T11 on real servers (the multi-server push, a leader killed between stage and activate, a server down at the delete, a restored cluster, and the base backup, the standby copy, the quiesce copy and the backup of phase 22 listing no file of the store); T12 (the C reader; the Go side is done); T13 (the hook); T15 (the browser test of a secret form: the page of the store has no secret form, the forms are the owners'); T16 on a real server (the unit test covers every step); T18's PostgreSQL part is done, the rest in the cluster test; the chart and operator field for `secrets-key-file`; the test of R-M3 through two real servers (the unit test of the internal API covers the logs).

### 17.7 After the independent security review of 9732ccdda6 (two high, five medium, the lows)

- **H1, an external key that is missing destroyed the store.** With `secrets-key-file` set, `KeyLost` looked at the default path only, and `Local.Start` moved every sealed file aside to a name that the next start swept away. Now `KeyLost` is false with an external key, `MoveAside` refuses (`ErrKeyUnavailable`), the files are reported `unreadable` and open again when the key is back; a moved-aside file ends in `.aside`, which no sweep of temp files touches, and `Forget`, `Delete` and `WipeAll` remove the aside copies of their id (M3). Tests: `TestExternalKeyMissingNeverMovesFilesAside`, `TestExternalKeyMissingKeepsEveryFileAcrossStarts` (three starts, files intact).
- **H2, the hook of 0.3.1 cannot read the new formats** (lifted on 2026-12-06: section 18). I did **not** extend the hook (no C build or PostgreSQL install is part of this branch). The fallback was taken: `Rekey` is refused (`ErrRekeyLDAP`) while any ldap.bind file exists or the stored-password gate is open; the default key file stays the raw 32 bytes of 0.3.x for such a store; an external key file is refused at open while the gate is open; a v2 ldap.bind file is never written (`Put` refuses the kind), so the LDAP path keeps writing the file the hook reads. When the hook reads the key ring and the v2 file (the 0.3.1 branch), these refusals are lifted in the same change.
- **M1** fence on every write, a `version` column and a conditional `Put` of the record, fail closed when the record cannot be read (a push and a promotion), and a receiver that cannot tell that it is in the map group refuses a transfer secret.
- **M2** `AuditUse` is one `UPDATE ... WHERE NOT deleted` (`Touch`); a test runs it against stages and a delete.
- **M4** `CheckSurroundings` reports `localKeyBesideExternalKey` (alert `secretSurroundingsUnsafe`) when an external key is configured and `<dir>/store.key` still exists; the guide has the migration step.
- **M5** a refused use stays in the report of its server for ten minutes; reading the state (List, Get, Activate) no longer clears the alert.
- **Lows** `,` is refused in a host; a `PutWire` marshals its values as `[redacted]` (the body of the call is made by `PutWire.Wire`); the token must be 1 to 64 hex characters; a stage for an existing secret with another owner is refused (`ErrOwnerChange`); an empty map group in the catalog of a cluster of several servers makes the pass do nothing instead of removing files; a refusal of the same secret is audited at most once a minute; the external key is read through one descriptor (the path is resolved, the target opened without following a link, type and mode checked on the descriptor) and a key with fewer than eight distinct byte values is refused.

### 17.8 After the second review (02e33e77dc and 931de7aca9)

- **H-A, a write outside a task had no fence.** Every write call needs a fence header, and the REST discard, a stage or a delete of an owner outside a task step, and the reconcile loop have no task. `Service` now gives every such call the synthetic fence `OpFenceTask` (the reconcile loop: `ReconcileFenceTask`) under the term of the scheduler (`Service.Term`); a call inside a task keeps the token of its run. The receivers refuse an older term (409 `fenced`). The simulated network of `credsvc` checks the header and the epoch like the internal API (no header, or a lower epoch than one seen, is refused), and `TestTheSyntheticFencesOfTheStoreAreAcceptedAndAnOlderTermIsNot` does it over real HTTP.
- **M-A, a ring left by an early rekey.** `Stage` and `Install` of the file of 0.3.x (the LDAP path) now refuse with `ErrLDAPKeyFormat` when `store.key` is a key ring or an external key is set; the message says how to recover. The open of the store with an external key no longer fails when the gate is open: only the LDAP kind fails, every other kind works.
- **M-B, a key that is away is not a damaged file.** `SlotReport.KeyUnavailable` tells the two apart. For a server whose key cannot be read the reconcile neither unlinks nor pushes; it raises `secretUnreadable` with a text that says the files are kept. `RemoveSlots` (Forget) refuses while an external key cannot be read.
- **M-C, the key file.** The open is tried again twice after 50 ms (a Kubernetes Secret swaps `..data` while it is updated). A key file of root with mode 0640 is read only when its group is the primary group of the service process: with Kubernetes `runAsGroup` must equal `fsGroup`. A key with a trailing line break, or text that is not 32 raw bytes, says so.
- **M-D, which database a receiver reads.** A receiver reads the record from the system database of **its own instance** (`kingres_system` on the local instance, as the service role). Only the servers that host an instance of the map group have that database. On any other server the read fails with SQLSTATE 3D000 or 42P01, which the reader reports as `ErrRecordsNotHosted`: there the other checks stand (the fence of the leader, the audience, the kind, the binding that the file will carry, the generation). Any other failure to read the record (a database that is down, a timeout) is a refusal (fail closed); the next pass of the leader retries.

### 17.9 Phase 22 uses the store (2026-12-08, branch 040-fu)

Phase 22 now calls the store as 17.5 says: the owner kind `backupRepository` (provider: `internal/backup/service/store.go`), the kinds `backup.s3` and `backup.repokey` open at start-up, the writes are `Rotate` with the check of the bucket, a user opens a secret with `Local.Open` (kingresd) or `secretstore` in its own process (the archive helper). Two findings for the store: the binding of `backup.s3` allows `https` only, so keys for an `http` endpoint (a loopback fake of a test, an acknowledged plain endpoint) cannot be kept; and `Stage` needs every server of the audience to answer, so a key change while a server is down stays staged until the reconcile finishes it. Details: [backup-restore-phase22.md](backup-restore-phase22.md), the note of 2026-12-08.

## 18. The hook reads what the store writes (2026-12-06, branch 040-ldap-hook-v2)

Section 17.7 (H2) took the fallback: `Rekey` and an external key file were refused (`ErrRekeyLDAP`, `ErrLDAPKeyFormat`) whenever a stored LDAP bind password existed or could exist, because the library `kingres_ldap_password` of 0.3.1 read only a raw 32-byte `store.key` and the JSON file of 0.3.x. 0.3.1 opens that gate by default, so in practice no rekey and no external key were possible. The coordinator decided to teach the library the new formats and to lift the refusals in the same change.

**What the library reads now.**

1. **The key source.** The setting `kingres_ldap_password.key_file` (`PGC_POSTMASTER`, empty by default, written by `kingresd` into the managed file of every instance when the config key `secrets-key-file` is set and the library is in the preload list, next to `store_dir`). With it set, the key comes from that file only (the default `<store_dir>/store.key` is ignored, as in the Go store); without it, from `<store_dir>/store.key`. A change of the setting needs an instance restart (like `store_dir`); until then the old source is read and a login whose secret does not open is refused.
2. **The key file has the two forms of section 17.2**: exactly 32 raw bytes (key id 1), or `KSK2` and a line feed followed by the JSON key ring `{"current":N,"keys":[{"id":N,"key":"<base64>"}, ...]}` of one or two keys (unique non-zero ids, 32 bytes each, `current` among them). The ring is read with a small strict reader of its own over a stack buffer (not the server's JSON parser, whose token copies would leave the root key in freed memory of the login backend), and wiped after use. An external file must pass the rules of `readExternalKeyFile`: the path is resolved (a mounted Secret is a link), the target opened without following a link, a regular file, and either owned by the server user with no access for group or others, or owned by root with a mode up to 0640 and the group of the server process; at most 8 KiB; every key with at least eight distinct byte values. The default `store.key` keeps the checks of 0.3.1 (own directory, private, no link).
3. **The two sealed formats.** The JSON file of 0.3.x (no key id: each key of the ring is tried, the current one first, as the Go `open` does) and the v2 file of 17.2 for the kind `ldap.bind` (the key is the one whose id the header names; `HKDF-SHA-256(root, no salt, "kingres-secret-v2" 0x00 "ldap.bind" 0x00 name)`; the authenticated data is the length-prefixed list of 17.2 with the slot `active`; the plaintext document `{"f":{"password":"<base64>"},"t":"<token>"}` is read by a strict reader over the stack buffer, so the password is never in a parser's heap copy). A v2 file of another kind is refused. The binding of a v2 file is the same canonical tuple as the `tuple` of a 0.3.x file: the digits of the reference and the matched rule are checked against it exactly as before, before any key is read.
4. **Cross-language specification.** The Go store writes, the C library reads; the committed fixtures `t/fixture/rekeyed`, `t/fixture/window` and `t/fixture/external` are written by the Go store (`TestWriteHookFixture`) and read back by both sides.

**The window of a rekey.** `Rekey` writes the ring with both keys first, then re-seals the files one by one (each a rename), then drops the old key. A login that reads a sealed file and a key file at two moments can see a file sealed under an id that the ring it read does not hold yet or any more (file re-sealed after the ring was read, or the old key dropped after the file was read). The library reads the sealed file and then the key file, and when the result is "the key id is not in the ring" or "does not open", it reads both again, up to three times, 20 ms apart. Anything else (a mode, a missing file, a wrong destination) is final at once. In a rekey of the default provider a login is therefore never refused for the window; with an external provider the same holds while the administrator's file holds both keys until the rekey is done (the rule of 5.3).

**Failure.** Unchanged (G6): the login is refused with `LDAP authentication failed` and the server log gets one DETAIL line with a fixed reason; new reasons: "the key file cannot be read or is not private to the server user", "kingres_ldap_password.key_file is not an absolute path", "the key ring is damaged", "the stored secret is not an LDAP bind password" (a v2 file of another kind); a key that does not open the file keeps the old reason. Never the password, a key, a path from a file or a byte of either.

**What the Go side does.** `ErrRekeyLDAP`, `ErrLDAPKeyFormat` and the checks that raised them are removed: `Rekey`, an external key file, and `Stage`/`Install`/`Promote` of an LDAP secret under a ring or an external key work. The LDAP path still writes the file of 0.3.x (`Put` still refuses the kind `ldap.bind`; moving that path to v2 is separate work), so after a rekey a store can hold v2 files (the ones the rekey converted) and 0.3.x files (written later under the current key); the library reads both.

**One condition that the library cannot check.** The library is loaded once, at the start of the instance. A package upgrade replaces the file, but an instance that has not been restarted since still runs the library of 0.3.1, which reads neither the ring nor the v2 file. The upgrade procedure already restarts every instance (the preload list changes, 0.3.1 section 6, and `docs/guide/upgrade.md`); a `secret rekey` or an external key file on a server whose instance has not been restarted since the upgrade to 0.4.0 turns the stored-password logins off until it is. The module version is now 0.2 (`pg_get_loaded_modules()` shows it); a check from the store would need a connection to the instance and is not built (listed as open).

**Tests.** Go: the six tests that closed the gate to reach the store without it no longer do; a rekey of a store with an LDAP secret works and is read back by `Active`; fixtures. C (`t/001_hook.pl` unchanged, 244 checks; `t/003_keyformats.pl`, 249 checks, with a mutant check for the re-read and for the ring order): every format and source reads the stored password; a wrong key, a key id that is not in the ring, a damaged ring, a v2 file of another kind, a changed v2 header, a key file that is not private or is a directory refuse with the fixed reason; a rekey run by the Go store while the hook reads (live, when Go is at hand) never refuses.

### 18.1 After the independent review of a8951795ce (2026-12-06)

- **M1, an instance that was not restarted keeps the older library.** The open point of section 18 is now a check. `Manager.HookLibraryStale` (`internal/instance/hookstale.go`) looks at every local instance that is running and has `kingres_ldap_password` in its preload list: it is stale when the library file is newer than the start of the postmaster (line 3 of `postmaster.pid`), when `/proc/<pid>/maps` shows the library as `(deleted)`, or when the library is in no mapping of the postmaster. An instance that is not running is not checked. Two places ask it: `Store.Rekey` (a guard set by `kingresd`, so the local call, the task `secret.rekey` and the peer call `/secrets/rekey` all pass it) refuses before any file is touched, with the instance named and "restart the instance first"; and `kingresd` with `secrets-key-file` set holds only the LDAP kind while one is stale (`hookHold`, `cmd/kingresd/hookhold.go`; the coordinator chose availability first): the gate of the stored password is closed (`secretstore.SetLdapHold`: LDAP secret operations are refused with the reason, a rule that names a stored password is rendered as `reject`), no `key_file` is written to the instances, the log names the instance, and the finding `ldapLibraryStale` is added to the check of the surroundings, so the existing alert `secretSurroundingsUnsafe` is raised (no contract change: the finding code is part of the alert subject). Every other kind works with the external key. The check repeats every minute: when no instance is stale the key file is given to the instances again and the gate stays closed with the reason "restart every instance once more" until every running instance runs with the setting (`HookKeyFileApplied`: the running postmaster is asked for its value of the setting; see 18.2); then the gate opens by itself, with no restart of `kingresd`. The managed file is written with the key file at the next render (the start of `kingresd`, or any change of the settings of the instance), so after the first restart of the instances restart `kingresd` and then the instances once more; the finding says which step is next. The 0.3.1 library with `key_file` in `postgresql.conf` only warns about an unknown setting and drops it, which is the same case. The upgrade guide and the credential-store guide have the step "restart every instance before `secret rekey`". Tests: `TestHookStaleness` (fake data directory and maps), `TestRekeyGuardRefusesBeforeTouchingAnyFile`.
- **L1.** `t/003_keyformats.pl` adds a key file and a sealed file over 8192 bytes (refused as an impossible size, no overrun), a sealed file that is a symbolic link (refused), and Go-sealed v2 files whose document is not in the form the store writes (`TestSealBadPlaintextForHook`: duplicate member, trailing text, bad base64, a password over 1024 bytes, an extra member, an escape; each refused, the form the store writes is read).
- **L2.** An external key file whose content is damaged or of the wrong size is read again with the three tries of the rekey window, so a file that is written in place is not refused for being seen half written; the guide tells the administrator to replace the file atomically (a rename).
- **L3.** Decision: the reader is **not** relaxed further. It already takes white space between tokens and any order of members; it refuses escapes, extra members and white space inside a key, because the reader works in place on the buffer and a wider grammar would have to copy key material. The guide states the exact form.
- **L4.** Nothing to do (a database superuser reads the store: accepted, Q5).

### 18.2 Fewer restarts for a new or changed `secrets-key-file` (2026-12-07, follow-up of 18.1)

18.1 left three restarts in a row: the instances, then `kingresd`, then the instances again. This section says what forces each one, what the smallest safe change is, and why the hold stays correct.

**What forces each restart today.**

1. *The first instance restart* is real: the library is mapped once, and an instance that runs the library of the release before cannot read a ring or a key file. Nothing in `kingresd` can replace it. (It is already done by the package upgrade of 0.4.0, which restarts every instance, so on a normal upgrade it is not an extra step.)
2. *The restart of `kingresd`* is forced by two things. (a) `secrets-key-file` is a config-file-only key read at start (`fileOnly` in `internal/config`); that restart is unavoidable and is the one that sets or changes the key. (b) A second, avoidable cause: while an instance was stale, `hookHold` gave the renderer an empty key file, so the instance restarted in step 1 came up with a managed file without `kingres_ldap_password.key_file`; and nothing rendered the file again when the hold lifted, because `EnsureConfig` judged a file current from the preload list alone. Only a start of `kingresd` that found some other change (or a settings write) rewrote it.
3. *The second instance restart* is a consequence: the setting is `PGC_POSTMASTER`, so an instance reads the file only at its start, and the first restart had read a file without the line.

**The smallest safe change.** Two parts, no change in the C library (one source for PG18 and PG19 is untouched), no REST or CLI change.

- `EnsureConfig` also compares the key file line of the managed file with the line the renderer writes now (`keyFileLineDiffers`: set, changed or removed), and renders the file again when they differ, which also reloads a running instance so that it shows `pending_restart`. `kingresd` runs `EnsureConfig` for every instance at its start, so the restart of `kingresd` that sets or changes `secrets-key-file` now writes the line into the files at once.
- `hookHold` always gives the key file to the renderer; the stale state no longer withholds it. The hold is only about the gate of the stored LDAP bind password.

New sequence: set or change `secrets-key-file`, restart `kingresd`, restart each instance once. A stale instance needs no second restart: its one restart gives it the current library and the key file together, and the hold lifts itself. If the instances are restarted first (the upgrade does that), the file is written at the start of `kingresd` and one more instance restart follows, as before, but never a restart of `kingresd` for rendering. Three restarts become two (`kingresd`, then the instances), and on an upgrade with the key file set before the package changes, the upgrade restart of the instances is the only instance restart.

**How the hold stays correct.** The gate (`secretstore.SetLdapHold`, the finding `ldapLibraryStale` on the alert `secretSurroundingsUnsafe`) is closed while either of two conditions holds, and `hookHold.Check` is the only place that decides. It asks both on every call (the tick of one minute, and a recheck after every `EnsureConfig` that changed a file or reloaded an instance and after every start of an instance); there is no memory of an earlier answer.

1. A running instance has an older library mapped (`HookLibraryStale`, unchanged except that an error of `Running` is now an error of the check, not "not stale"). A stale instance that gets the line at a reload ignores it with a warning, so rendering earlier opens nothing.
2. An instance does not use the current key file (`HookKeyFileApplied`). **Which question, and why.** The setting is `PGC_POSTMASTER`: a reload records the new line and shows `pending_restart`, but the postmaster keeps the value of its last start. So the check asks the running instance itself, with a service connection, for `setting` and `pending_restart` in `pg_settings` (name `kingres_ldap_password.key_file`) and compares the value with the path of `secrets-key-file`. Facts on PostgreSQL 18 and 19: a placeholder row never appears in `pg_settings` (`add_placeholder_variable` sets `GUC_NO_SHOW_ALL`); under a prefix that the library reserved with `MarkGUCPrefixReserved`, an older library yields no row at all, so no row is an error and counts as not applied; after a reload without a restart a `PGC_POSTMASTER` custom setting shows its old value (and `pending_restart` true). No filter on the description is needed. We do not use `pending_restart` or `sourcefile`: both describe the file (what a reload saw) and say nothing about the value in use, and `pending_restart` is false on an instance that never reloaded. We do not use file times: they say when a file was written, not what the postmaster has. An unrelated rewrite of the managed file therefore cannot close an open gate when the running value is right, and cannot leave it open when it is wrong.

   Fail closed, per instance with the library: a running instance that cannot be asked (no reader, no connection, a failed query, no such setting, an empty value) is **not applied**; an error of `Running` is **not applied**; a wanted line that cannot be built is **not applied**. An instance that is **not running** cannot use a stored password; it counts as applied only when its managed file already carries exactly the current line (what its next start reads). A stopped instance with an old file therefore keeps the gate closed until `EnsureConfig` has rendered the new line, so an instance that is started from an old file is never seen as applied, even when the first check ran while nothing was up.

Sequence that the earlier version got wrong and the tests now pin (scenario of the review, finding H1): the key file is changed; the host restarts, so no instance runs at the first check; the old design opened the gate (judging only while held or at the first check); kingresd started the instance from the old file; `EnsureConfig` rendered the new line, which a reload cannot apply; nothing checked again. Now the stopped instance with the old file holds the gate at the first check; the start is followed by a recheck, which asks the postmaster and finds the old value; the render is followed by a recheck; and the gate opens only when the postmaster answers with the new path (after the restart).

**A check cannot hang the gate (third review, H1).** Every check, the tick as well as a recheck, has its own deadline of 30 seconds, and the questions run in a goroutine so that one that ignores its context still ends the check at the deadline. A check that does not finish counts as not applied: the gate closes and the reason says "did not finish in time". The state (`held`, `reason`) has a mutex of its own that is never held while a question is asked, so `Findings` (the check of the surroundings and its API) never waits behind the network. A recheck is only a request: `Manager.SetHookRecheck` is given `hookHold.Request`, a non-blocking send into a channel of capacity one, and the single worker (`Run`) answers it; a burst of starts and renders costs at most one running and one pending check, not a goroutine each.

**The reason names the case (M4).** The held reason, the log line and the finding carry the cause of the first instance that is not applied: no reader, no service connection (the service is off, a standby copy is in progress), the query failed, no row (an older library), another value with or without `pending_restart`, not running with an old file, `Running` failed, or the deadline. Only instance numbers and error texts of the connection are in it, never a secret or key byte.

**An instance that already waits for its restart is not reloaded again (M2).** When the managed file is current and a running instance has another value, `EnsureConfig` reloads it only if `pending_restart` is false; with it true the instance already knows the line and another SIGHUP would only fill the log.

**Boot order (L3).** `svc.Resume` starts the instances of this server; before the change `EnsureConfig` ran later (`configParts.start`), so an instance that kingresd itself started at boot came up from a file without the new line and needed a second restart. `kingresd` now calls `EnsureConfig` for every instance, with a `secrets-key-file` set, before `svc.Resume`; the later call is a no-op. An instance that was already running before kingresd restarted still needs one restart, as written above.

**Crash between render and reload (L6).** If kingresd ends after it wrote the line and before the reload, the next `EnsureConfig` finds a current file and used to do nothing. It now also asks a running instance for its value and reloads when it differs from the wanted one (a reload is harmless when the instance already knows), so the instance shows `pending_restart` as it would have.

**What the log and the finding carry.** The held log line names the path of `secrets-key-file` (attribute `secretsKeyFile`) and the reason; the managed file holds the same path. Never a byte of the key: the key file is read only by the library and by the store, and the line compared is built from the path with the quoting of the renderer. A test writes a marker into the key file and checks that the log, the finding and the held message do not contain it.

**Left as it was.** A key file that is removed from the config leaves a running instance with the old line until it restarts (a store opened with the default key cannot open what the old key sealed, so the login fails closed). A real check against PostgreSQL that the placeholder row and the value read are what this section says is owed (heavy; see below).

**Tests.** `TestHookHold*` (stale holds and still gives the key file; a check with nothing running opens and a later unapplied answer closes; the log names the path and no key), `TestHookKeyFileAppliedAsksTheRunningInstance`, `TestHookRunningErrorIsNotApplied`, `TestHookKeyFileGateHeldWhenInstanceStartsFromOldFile` (the scenario above), `TestEnsureConfigReloadsARunningInstanceWithAnotherKeyFileValue` (L4, L6), `TestEnsureConfigCallsTheRecheck`, `TestKeyFileLineFollowsTheConfiguredKeyFile`, `TestEnsureConfigRendersTheKeyFileWithoutOtherChange`. Mutants: removing the comparison from `EnsureConfig`, withholding the key file while stale, comparing only the name of the setting, judging only while held (the old condition), and counting an error of `Running` as applied each fail a test. Owed (heavy): the read of `pg_settings` for the setting (value after a reload without restart, and after the restart) and a real two-instance run on PG18 and PG19 that sets the key file with `kingresd` restarted once and the instances once, and logs in with a stored LDAP password (`TestStoredLdapBindPasswordRotation*` family on the `r8` lane).

**Note on rule 224 and the counter (2026-12-08).** Phase 22 keeps `cred_generation` in `kingres_cp.backup_repository` as a plain counter of the key changes that the repository shows. It is derived from no secret and from no value, so rule 224 (no number derived from a secret in the system database) holds; the fingerprint and the salt are gone. Two administrators who set keys at the same time are serialised on it, and the task input carries it. A later change may read the store's own generation instead.
