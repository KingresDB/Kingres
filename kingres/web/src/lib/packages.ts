// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Words for the package state of a server (contract 0.41.0, getServerPackages) and for the confirmation of a language.
import type { ServerFileState, InstalledPackage } from '@/api/types'

export const yesNo = (b: boolean): string => (b ? 'yes' : 'no')

const KEYTAB: Record<string, string> = {
  ok: 'in place',
  missing: 'not placed on this server',
  notReadable: 'the service user cannot read it',
  wrongOwner: 'not owned by root',
  tooOpen: 'mode wider than 0640',
  empty: 'an empty file',
  unknown: 'could not be checked',
}

const PAM: Record<string, string> = {
  default: 'default (denies every login)',
  modified: 'changed by the administrator',
  missing: 'not there',
  unreadable: 'could not be read',
  unknown: 'could not be checked',
}

/** One line for the state of the keytab or of the PAM service file. A state that this console does not know is shown as it is. */
export function describeServerFile(kind: 'keytab' | 'pam', f: ServerFileState): string {
  const table = kind === 'keytab' ? KEYTAB : PAM
  return table[f.state] ?? f.state
}

export function describePackages(list: InstalledPackage[]): string {
  return list.length === 0 ? 'none' : list.map((p) => `${p.name} ${p.version}`).join(', ')
}

/** The words that an untrusted language is confirmed with. The identifier is what the request carries. */
export const UNTRUSTED_LANGUAGE_TEXT =
  'Functions in this language run with the rights of the server’s service user, which can read the key of the certificate authority, the ledger signing keys and the credential files of this cluster. Every database administrator of the cluster who may create functions in it gets that power.'

export const PUBLIC_USAGE_TEXT =
  'PostgreSQL grants USAGE on a trusted language to every role (PUBLIC) when it is created, so every role that may create functions could run code of this language inside the server, in a compartment that is a weaker boundary than the rest. The console revokes USAGE from PUBLIC on every server; you grant it to the roles that need it.'

/** The confirmation text for the identifier that a catalogue entry names, or null for an entry that needs none. */
export function languageText(id: string | null | undefined): string | null {
  if (id === 'untrusted-language-v1') return UNTRUSTED_LANGUAGE_TEXT
  if (id === 'public-usage-language-v1') return PUBLIC_USAGE_TEXT
  return null
}
