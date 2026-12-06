<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0062: The stored LDAP bind password is held out of 0.3.0

- Status: Accepted (owner decision of 2026-12-04, revising R-P16-1 of 2026-11-30); **carried out in 0.3.1** (see "Lifted in 0.3.1" at the end: the hold-out is over, the real fix is built)
- Date: 2026-12-04
- Source: [../design/build-options-phase16.md](../design/build-options-phase16.md) (sections 4.3 and 4.3a, decision R-P16-1), the independent security review of phase 16 (finding H1); the work log of 2026-12-04

## Context

Decision R-P16-1 accepted that the bind password of an LDAP search-and-bind rule stands in clear text in `pg_hba.conf`, because PostgreSQL reads `ldapbindpasswd` from there, and told the administrator plainly. The independent security review (finding H1) showed a further path that the decision did not weigh: when a login fails, PostgreSQL writes the **matched line of `pg_hba.conf`, password included, to its log** (the DETAIL of the failed login), so the password reaches the log files, their rotation and everything that collects them. The text of the exposure in the guide and the console did not say that.

## Decision

1. **Increment 9b (the stored bind password) is held out of 0.3.0.** The real fix is design option (c): the `ldap_password_hook` of PostgreSQL with an encrypted value in the file, so that no clear text is written. It is planned for 0.3.1.
2. **No contract change.** The six operations stay in the contract. `setLdapBindSecret`, `activateLdapBindSecret`, `deleteLdapBindSecret` and `confirmLdapBindPasswordChanged` answer 422 `unsupported_operation` with the sentence "Storing an LDAP bind password is not available in this release; it is planned for 0.3.1. Use simple bind or search and bind with an anonymous search." The two reads stay and are empty on an install that never stored one.
3. **A rule that names `bindPasswordRef` is refused in validation** with the same sentence (field `/rules/N/options/bindPasswordRef`). Simple bind and search and bind with an anonymous search are unchanged.
4. **The renderer never writes `ldapbindpasswd`.** A rule that names a reference is written as `reject`, and a guard at the end of the render fails the write if the option appears in any line.
5. **One gate.** `secretstore.StoredPasswordAvailable()` (`internal/secretstore/gate.go`) is false in 0.3.0. All the code of the store, the tasks, the alerts, the console panel and the commands of `kingres-cli` stays; the console panel shows the sentence and no form (`ldapSecretsGate` in `web/src/lib/ldap-secrets.ts`), the commands carry "held out" in their help and get the server's refusal, and the cluster tests of the feature skip (`storedPasswordHeldOut`). Release 0.3.1 flips the three gates together with the fix.
6. The defensive redaction of `ldapbindpasswd` in the log readers of `kingresd` stays.

## Consequences

- 0.3.0 has no path that puts a directory password into `pg_hba.conf` or into the PostgreSQL log. Enterprises that need a service account for the search wait for 0.3.1; an anonymous search works where the directory allows it.
- The code of 9b is kept and tested with the gate open (unit and host tests), but it is not exercised by a cluster test in 0.3.0.
- R-P16-1 is revised: its text stays in the design as history, with the revision beside it.

## Lifted in 0.3.1

Release 0.3.1 builds design option (c), as decision 1 said, and opens the gate of decision 5. The design is [../design/ldap-password-hook-0.3.1.md](../design/ldap-password-hook-0.3.1.md). In short:

- `pg_hba.conf` carries `ldapbindpasswd="kingres-ldap-ref:1:<name>:<digits>"`, a reference and not a password. The preload library `kingres_ldap_password` (`contrib/kingres_ldap_password`, a new item of the Debian package, the RPMs and the image; one source for PostgreSQL 18 and 19; no core patch) sets `ldap_password_hook`, opens the active slot of the sealed store that `kingresd` already keeps, and returns the password to the server at login. A failed login logs the matched line, which holds the reference only.
- Decisions 2 to 4 and 6 stand as history for 0.3.0. In 0.3.1 `secretstore.StoredPasswordAvailable()` is true, the six operations work, a rule may name `bindPasswordRef`, and the renderer writes the reference; the guard at the end of the render and the start filter now refuse any `ldapbindpasswd` that is not a reference. The gate stays as the one switch, closed by the tests of the hold-out.
- The library is in the fixed preload list, so the release changes the preload list: the rolling upgrade refuses it and 0.3.0 to 0.3.1 is the manual procedure with one restart of every instance.
- The exposure that remains is told before a password is stored (the acknowledgement stays, so the contract is unchanged): the key is on the same disk, so code that runs as the service user can read it. The spread is removed: no instance directory, backup, standby copy, `pg_hba_file_rules` row, log line or process title holds the password.

## Alternatives considered

- **Ship it with the exposure told, as R-P16-1 said.** Not chosen: the log path makes the exposure wider than the decision described.
- **Remove the code.** Not chosen: 0.3.1 needs the store, the tuple binding and the rotation; only the file format changes.
