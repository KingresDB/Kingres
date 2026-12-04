// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The words of the stored LDAP bind password (contract 0.40.0, phase 16, increment 9b). The exposure is told plainly before the password is stored: decision
// R-P16-1 accepts that PostgreSQL reads the bind password in clear text from pg_hba.conf, so it is in the file of every server.

/** The text that the administrator confirms before a password is stored (decision R-P16-1). */
export const CLEAR_PASSWORD_TEXT =
  'The bind password is written in clear text in the access file pg_hba.conf of every server, so it is also in every base backup and every standby copy, and any database superuser can read it with the view pg_hba_file_rules. Give the bind account read access to the user entries and nothing else, and change its password when a server is removed.'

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
 * The stored bind password is held out of 0.3.0 (owner decision of 2026-12-04, revising R-P16-1): PostgreSQL writes the matched line of pg_hba.conf, password
 * included, to its log when a login fails. The server refuses the operations (422 unsupported_operation) with this sentence. The panel shows it and nothing
 * else; release 0.3.1 sets `available` to true when the real fix ships. The tests of the panel set it for their own run.
 */
export const HELD_OUT_TEXT =
  'Storing an LDAP bind password is not available in this release; it is planned for 0.3.1. Use simple bind or search and bind with an anonymous search.'
export const ldapSecretsGate = { available: false }
