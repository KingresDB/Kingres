// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The words of the stored LDAP bind password (contract 0.40.0, phase 16, increment 9b). The exposure is told plainly before the password is stored: decision
// Release 0.3.1 (ADR 0062, docs/design/ldap-password-hook-0.3.1.md): the password is sealed in the store of every server and pg_hba.conf carries only a reference,
// which the library kingres_ldap_password turns into the password at login. What stays is the exposure to code that runs as the server user, said below.

/** The text that the administrator confirms before a password is stored (decision R-P16-1, revised for 0.3.1). */
export const CLEAR_PASSWORD_TEXT =
  'The bind password is kept sealed in the secret store of every server, and the access file pg_hba.conf, the base backups, the standby copies, the view pg_hba_file_rules and the server log carry only a reference to it, never the password. The key of the store is on the same disk, so code that runs as the server user (a database superuser through COPY FROM PROGRAM or an untrusted-language function) can still read it, and the login process holds it in memory while it binds. Give the bind account read access to the user entries and nothing else, and change its password when a server is removed.'

/** Characters that the password cannot contain, said before the request is made (the server refuses them too). */
export function passwordProblem(pw: string): string | null {
  if (pw === '') return 'Enter the password of the service account.'
  if (pw.length > 256) return 'The password is too long (256 characters at most).'
  // eslint-disable-next-line no-control-regex
  if (/["\\\u0000-\u001f\u007f]/.test(pw))
    return 'The password cannot contain a double quote, a backslash or a control character: the access file cannot carry them.'
  return null
}

/** The state of a server in plain words. */
export const SECRET_STATE_LABEL: Record<string, string> = {
  current: 'up to date',
  behind: 'behind: its rules are rejected until it is up to date',
  stagedOnly: 'has only the staged password: its rules are rejected',
  missing: 'does not have it: its rules are rejected',
  unreadable: 'its file cannot be opened: its rules are rejected',
  tombstoned: 'deleted',
  unknown: 'could not be read',
}

export function describeSecretState(state: string): string {
  return SECRET_STATE_LABEL[state] ?? state
}

/**
 * The stored bind password was held out of 0.3.0 (owner decision of 2026-12-04): PostgreSQL writes the matched line of pg_hba.conf, password included, to its log
 * when a login fails. Release 0.3.1 ships the real fix (a reference in the file and the library kingres_ldap_password), so the gate is open. The sentence is what a
 * server that has the feature switched off answers; the panel shows it and nothing else when `available` is false.
 */
export const HELD_OUT_TEXT =
  'Storing an LDAP bind password is not available on this server. Use simple bind or search and bind with an anonymous search.'
export const ldapSecretsGate = { available: true }
