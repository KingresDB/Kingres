// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The words of the shared credential store (contract 0.43.0; ADR 0067). What protects a secret and what does not is told before anything is
// saved anywhere that uses the store, and never softened (decision Q5 of 2026-12-05).

/** What the sealing protects and what it does not (design 5.1 and the threat model). */
export const PROTECTION_TEXT =
  'Each server seals every secret it holds under a key of its own, and the key is never sent to another server. With the default key file the key lies on the same disk as the sealed files, so the sealing protects a copy of the files (a base backup, a support bundle, a copy of the system database, a stolen disk image taken without the key). It does not protect against a person who can read both as the service user, nor against a file backup of the whole data directory. A key file that you provide from outside the data directory (the setting secrets-key-file in the config file) protects the whole-directory backup and the stolen disk as well. A database superuser, and a member of pg_read_server_files or pg_execute_server_program, can read the store, because the instances run as the same operating-system user as the control plane; root can read everything. A server that is removed keeps what it held until it is wiped, so change a secret at the external system when a server that held it is removed.'

/** The state of one server's file of a secret in plain words. */
export const STORED_SECRET_STATE_LABEL: Record<string, string> = {
  ok: 'up to date',
  behind: 'behind: the leader pushes it again',
  missing: 'does not have it',
  unreadable: 'its file cannot be opened (the key is lost or the file is damaged)',
  bindingMismatch:
    'its file does not carry the binding of the record, or a user refused to use it for another place',
  staged: 'has the staged generation, waiting for the activation',
  unreachable: 'did not answer',
}

export function describeStoredSecretState(state: string): string {
  return STORED_SECRET_STATE_LABEL[state] ?? state
}

/** Why a secret of a transfer or of a mirror is listed on fewer servers than the others: it is kept only where it is used. */
export const MAP_GROUP_AUDIENCE_TEXT =
  'Kept only on the servers of the map group (shard group 0), the servers that can become the manager leader, which runs the transfers and the mirrors. The other servers never hold it, so they are not listed.'

/** The kinds of secret in words. */
export const STORED_SECRET_KIND_LABEL: Record<string, string> = {
  'ldap.bind': 'LDAP bind password',
  'backup.s3': 'Object-store access key',
  'backup.repokey': 'Key of an encrypted backup repository',
  'transfer.connection': 'Login of another PostgreSQL server',
  'transfer.role': 'Replication password of a transfer',
  'cdc-source': 'Login of the source of a mirror',
}

export function describeStoredSecretKind(kind: string): string {
  return STORED_SECRET_KIND_LABEL[kind] ?? kind
}
