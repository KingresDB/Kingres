<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# The stored LDAP bind password through `ldap_password_hook` (release 0.3.1)

- Status: built on the branch `031-ldap-hook`; the real login with a directory is not yet run (see "What is verified and what is owed")
- Date: 2026-12-05
- Decision: owner, 2026-12-04 (hold-out of 0.3.0, [ADR 0062](../adr/0062-the-stored-ldap-bind-password-is-held-out-of-0-3-0.md)) and 2026-12-05 (the library is a new item of the Debian, RPM and Docker packages)
- Continues: [build-options-phase16.md](build-options-phase16.md), section 4.3 (the exposure, option (c)) and section 4.3a (the secret store)

## 1. The problem and the one fix

PostgreSQL reads the bind password of an LDAP search-and-bind rule from the option `ldapbindpasswd` of a line of `pg_hba.conf`, and when a login fails it writes the matched line to its log (`auth_failed`, `src/backend/libpq/auth.c`: "Connection matched file ... line N: ..."). The password was therefore in the file, in every base backup and standby copy, in `pg_hba_file_rules`, and in the log. ADR 0062 held the stored password out of 0.3.0 for that reason.

Option (c) of 4.3 is built: **the file carries a reference, never the password, and a small preload library gives the real password to the server at login.** No core patch is needed: `auth.c` applies `ldap_password_hook` (a `char *(*)(char *)`, declared in `libpq/auth.h`, defined under `USE_LDAP`) to the text of `ldapbindpasswd` right before `ldap_simple_bind_s` for the search step of a search-and-bind login; it is called nowhere else, and it receives only that text (not the line, the rule or the user name). Both majors have it, with the same signature (read in the tree of 18 and in the installed headers of 19).

## 2. The pieces

| Piece | Where |
| --- | --- |
| The library `kingres_ldap_password` | `contrib/kingres_ldap_password/` (`src/kingres_ldap_password.c`, `src/pg_compat.h`, `Makefile`, `meson.build`, tests under `t/`). One source for 18 and 19; the only file that knows the major is `pg_compat.h`. Not an extension: no control file, no SQL, only a `shared_preload_libraries` entry. Built where the server has OpenSSL and not on Windows. |
| The reference | `secretstore.HookMarker` (`internal/secretstore/hook.go`) |
| The renderer | `internal/instance/hbaauth.go`, `render.go`, `hbapolicy.go` |
| The preload entry and the setting | `instance.PreloadLibraries` (`render.go`), `RenderManaged`, `SetLdapSecretDir` (`hbapolicy.go`), `cmd/kingresd/main.go` |
| The store (unchanged format) | `internal/secretstore/store.go`; the gate `secretstore.StoredPasswordAvailable()` is open |

## 3. The reference

`ldapbindpasswd="kingres-ldap-ref:1:<name>:<32 hex digits>"` where `<name>` is the name of the secret (the `bindPasswordRef` of the rule: 1 to 64 of letters, digits, `-`, `_`) and the digits are the first 16 bytes of the SHA-256 of the **canonical tuple** of the secret (4.3a A.2: the servers, scheme, port, `startTls`, bind DN and base DN that the password may be sent to). It is not a password and not a key: it is the same for every generation of a secret, so **a rotation does not change `pg_hba.conf`**; the generation that is active is the one the hook reads at the next login.

Why the digits: the renderer already checks, on every server, that the tuple of the rule equals the tuple of the active slot (A.2) and writes `reject` otherwise. The digits make the hook check the same at the moment of use, from the file it opens, so a store that changed between the render and the login (another tuple under the same name) is refused too.

The renderer writes a reference only when (a) the gate is open, (b) this server's store has an active slot of exactly this tuple with a password, (c) the installation has the library file (a server without it renders `reject`, the same line as a missing secret, so a reference is never sent to a directory as if it were a password), and (d) the TLS check of the LDAP client is verified (unchanged). A guard at the end of every render (`checkBindPasswords`) fails the write if any `ldapbindpasswd` of the file is not a reference of the library, and the start of an instance (`RejectBindPasswordLines`) turns a line with a clear password, from any source (an old file, a hand edit), into a `reject` line.

## 4. The library

**Loading.** `_PG_init` requires `shared_preload_libraries` (it is an error otherwise) and defines the setting `kingres_ldap_password.store_dir` (`PGC_POSTMASTER`, reserved prefix). It chains `ldap_password_hook` (the previous hook gets every value that is not a reference) and `ClientAuthentication_hook`. A server built without LDAP logs one line and does nothing (the symbol `ldap_password_hook` does not exist there, so the module never refers to it).

**What the hook does.** A value that does not begin with `kingres-ldap-ref:` goes to the previous hook unchanged. A value that begins with it and is not exactly a version-1 reference (another version, a damaged name or digits, no digits) is refused: it is never handed to the directory as a password. Otherwise it opens the **active** slot of the named secret in the store directory:

1. the directory must be absolute, a directory, owned by the user of the server process, with no access for group or others (`0700`);
2. `store.key` (32 bytes) and `<name>.active.sealed` are opened with `O_NOFOLLOW` and `fstat`: regular files, owned by the same user, no access for group or others, bounded size. An empty key is read again for 100 ms (a first writer is at work), then refused;
3. the sealed file is JSON written by `secretstore` (`{"v":1,"kind":"active","gen":N,"tuple":"...","nonce":"b64","ct":"b64"}`), read with the server's JSON parser (`common/jsonapi.h`; the same API in 18 and 19); the digits of the reference must equal the first 32 hex digits of the SHA-256 of `tuple`;
4. the key of the slot is `HKDF-SHA-256(root key, no salt, info "kingres-secret-v1")` (one block, written out with HMAC from OpenSSL), the cipher is AES-256-GCM with the 12-byte nonce, and the authenticated data is `"kingres-secret-v1" 0x00 name 0x00 "active" 0x00 gen 0x00 tuple`, exactly what `secretstore.associated` builds. A renamed file, another generation number, another tuple or another key does not open.

The same files are read at every login: there is no cache, so a rotation, a deletion or a key that goes missing is seen at the next login.

**Where the password is held.** In one static buffer of the login process (1 KiB), and nowhere else: the intermediate key, plaintext and key bytes are on the stack and wiped with `OPENSSL_cleanse` before the function returns. The hook returns the buffer to `auth.c`, which has no way to free it, so it is wiped by the library itself: from `ClientAuthentication_hook`, which `ClientAuthentication()` calls after the method has decided and before the answer is sent (success or failure), and at process exit. A login process lives for one connection, so the password is in memory for the length of the authentication. Nothing is put in a log line, an error text, a setting, a view or the process title; the failure texts are a fixed list of sentences (below), never text from a file.

**Failure.** The login ends with `FATAL: LDAP authentication failed for user "<user>"` for the client and, in the server log only, `DETAIL: The stored LDAP bind password "<name>" could not be used: <reason>.` with a reason from a fixed list: the setting is not an absolute path; the store directory is missing or not private; a file of the store is missing, cannot be opened or read, is not a regular file, is not private to the server user, or has an impossible size; the key has the wrong size; the file is not in the expected format; the secret is for another destination than the rule; the secret does not open with the key of this server; the secret has an impossible length; the reference is malformed. The name is shown only after it was checked to be a safe name. The server never binds with an empty or invented password (a directory may take an empty bind for an anonymous one).

**What the file of the failed login shows.** PostgreSQL's own line "Connection matched file ... line N: ..." still prints the rule, and the rule holds the reference. That is all it holds.

## 5. The setting and the preload list

`kingresd` sets `kingres_ldap_password.store_dir` to `<data dir>/secrets` (the store that it already keeps: `/var/lib/kingres/secrets`, `0700`, owner `kingres`, outside every instance directory) in `kingres-managed.conf` of every instance, **only when `kingres_ldap_password` is in the list** (the setting of a library that is not loaded is never written). The managed-settings table names it as managed, so a user cannot change it.

`kingres_ldap_password` is appended to `instance.PreloadLibraries`, the fixed head of the list every instance renders: `kingres_shard,kingres_ledger,kingres_columnar,pg_stat_statements,kingres_ldap_password`. It is an **optional** library in the sense of `optionalLibraries` (an installation without the file leaves it out of the list instead of failing to start, as for `pg_stat_statements`), and not sticky (no data depends on it). The release script reads that constant from `render.go` of the release and of the previous release tag (`kingres-release-tool preload-diff`): from 0.3.0 the direction is `add`, so the manifest of the release says `preloadChanges: true` and nothing needs to be declared by hand. It is loaded in every instance and costs nothing until a rule names a reference.

## 6. What an upgrade from 0.3.0 does

- The release changes the preload list, so the rolling upgrade from the console and `kingres-cli upgrade` **refuses it** (the preflight refuses a release that changes the preload list: `docs/guide/upgrade.md`). The upgrade from 0.3.0 to 0.3.1 is the manual procedure of the guide, with one restart of every instance in the safe order (standbys first, then primaries).
- The new package brings the library. `kingresd` of 0.3.1 renders the new list into the managed file of each instance at its start (as for any change of the fixed head, with the warning that it takes effect at the restart) and writes the setting. Until an instance is restarted it does not load the library; a rule that names a reference (none can exist before 0.3.1: the operations were refused) would then send the reference to the directory as a password and the login would fail with the directory's own error. The same procedure that restarts the instances makes it work.
- There is no data to migrate: the secret store of 0.3.0 was never written (the operations were refused), the file format is unchanged, and the REST contract is unchanged (the operations exist since 0.40.0 and only stop answering 422). The wording of the exposure changed in the console, the command-line help and the messages of the server, not in the contract (its description text is a change that the coordinator numbers with the contract; see the owed list).
- A server of 0.3.1 in a cluster with a server of 0.3.0: the store operations need every server (the stage reaches every server and names one that cannot), so storing a password is refused until the last server is upgraded; the library is not required on a server that holds no rule that names a reference.
- A cluster that ever wrote a clear `ldapbindpasswd` by hand: the start of the instance turns the line into `reject` (as in 0.3.0).

## 7. What stays exposed, said plainly

The key of the store is next to the sealed files and the server process, which reads both, runs as the same user as `kingresd`. So the library does **not** keep the password from code that runs as that user: a database superuser through `COPY ... PROGRAM` or a function in an untrusted language can read the key and the file, and so can anyone with the service user's files. What it removes is the spread: no file of an instance directory, no base backup, no standby copy, no `pg_hba_file_rules` row, no log line and no process title holds the password, and the key and the sealed files are in a directory that none of those carry. The console text and the guide say this before a password is stored (the acknowledgement stays, with the new text, so the contract needs no change). A directory password in memory of the login process during the bind is a property of every use of `ldapbindpasswd`.

Characters: the request path still refuses a double quote, a backslash or a control character in the password (the validation of 0.3.0 is unchanged). The file no longer carries it, so these limits are no longer needed for the file and can be lifted later without a format change.

## 8. What is verified and what is owed

Verified in this branch (private copies of the complete PostgreSQL 18 and 19 installs, which are built **without LDAP**):

- the module builds with `-Werror` on both majors from one source, and `t/001_hook.pl` (115 checks, `-DKLP_TEST_FUNCS` adds `klp_test_hook` that runs the function the server calls, with a failure as an ERROR of the call) passes on both: the stored password with quotes, backslash, hash, space and a non-ASCII letter comes back exactly; a value that is not a reference is passed on; a reference of another version, a malformed one, a name with a separator, an empty or too long name, no digits are refused; a missing secret, another destination, a renamed file, a changed ciphertext, a changed generation, a file that is not JSON of the format, a wrong key, a short key, a key or sealed file with group or other access, a directory with other access, a key that is a symbolic link, a missing key and an unset setting are refused with the fixed reason, no client message, log line, setting, `pg_stat_activity` row or process title holds the password, and the buffer is wiped by the end of the authentication. Mutants (digest check removed, private-file checks removed, no wipe) each make it fail.
- the fixture is a store written by `secretstore` itself (`t/fixture/`, made by `TestWriteHookFixture`), and `TestHookFixtureOpens` reads the same files with the Go code, so the C and the Go code are tested on the same bytes.
- the Go side: the renderer writes the reference and never the password (any character), a server without the library renders `reject`, the guard and the start filter, the preload list and the setting, the gate, the store's repair of an empty key left by a crashed first writer; the console, the command-line help and the messages say the new text.

**Owed** (no LDAP-enabled server and no directory on this machine, and the heavy slots belong to others):

1. `t/002_ldap_login.pl`: a real search-and-bind login through the hook against the throw-away OpenLDAP of `src/test/ldap` (needs a server built with `--with-ldap`, `slapd`, `ldap-utils`, `PG_TEST_EXTRA=ldap`; it is skipped otherwise). It checks the successful login, that the failed login logs the matched line with the reference and not the password, an unusable reference, and `pg_hba_file_rules`, `pg_stat_activity` and the process titles. **Written, not run.**
2. The cluster tests `TestStoredLdapBindPasswordRotation`, `TestStoredLdapBindPasswordSurvivesTheLeader`, `TestStoredLdapBindPasswordInCopies` (adapted to the reference) and the stored-password part of `TestLdapSearchBindAndSimpleBind`-style tests in `p16_ldap_linux_test.go` (the gate `storedPasswordHeldOut` is now `false`; they need the LDAP build, the library in the install and the container directory). **Adapted, not run.**
3. `TestRenderedBindPasswordParsesBackToOneRule` on an LDAP-enabled server (it skips on a build without LDAP).
4. The package tests: the new library in the Debian package, the four RPMs and the image, and the preload line of `flow.sh`; the manual upgrade from 0.3.0 with the instance restart.
5. The text of the contract descriptions of `acknowledgeClearPassword` and of `setLdapBindSecret` in `api/openapi.yaml` (they still say "clear text in `pg_hba.conf`"); this is the contract's own revision, which the coordinator numbers.
