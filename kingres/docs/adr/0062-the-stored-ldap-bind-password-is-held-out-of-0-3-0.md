<!-- SPDX-License-Identifier: AGPL-3.0-only -->
<!-- Copyright (c) 2026, RooyeKhat Media Co -->
# ADR 0062: The stored LDAP bind password is held out of 0.3.0

- Status: Accepted (owner decision of 2026-12-04, revising R-P16-1 of 2026-11-30)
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

## Alternatives considered

- **Ship it with the exposure told, as R-P16-1 said.** Not chosen: the log path makes the exposure wider than the decision described.
- **Remove the code.** Not chosen: 0.3.1 needs the store, the tuple binding and the rotation; only the file format changes.
