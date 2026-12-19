// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Remedies of the area: Databases, tables, schemas, snapshots, clones, atomic visibility, ledger and the workbench.
import type { Remedy, RemedyMap } from './types'

/** The refusals of this area whose first step is the same place whatever the database (a cluster setting, a ledger tab). */
export const dataRemedies: RemedyMap = {
  clone_snapshot_disabled: {
    label: 'Turn on clone and snapshots in Settings',
    to: { name: 'settings', hash: '#settings-clone-snapshot' },
    op: 'updateCloneSnapshotSettings',
    fix: { kind: 'setting', id: 'cloneSnapshot' },
  },
  signing_key_missing: {
    label: 'Create the first signing key',
    to: { name: 'ledger', query: { tab: 'signing' } },
    op: 'createLedgerSigningKey',
  },
  ledger_not_published: {
    label: 'Turn on the publication of the ledger',
    to: { name: 'ledger', query: { tab: 'publication' } },
    op: 'updateLedgerSettings',
  },
  ledger_witness_policy_invalid: {
    label: 'Change the witness policy',
    to: { name: 'ledger', query: { tab: 'witnesses' } },
    op: 'updateLedgerWitnessSettings',
  },
  data_transfer_disabled: {
    label: 'Turn on data transfer in Settings',
    to: { name: 'settings', hash: '#settings-data-transfer' },
    op: 'updateClusterSettings',
    fix: { kind: 'setting', id: 'dataTransfer' },
  },
}

// Prerequisites that a page names itself (a blocked button, an empty state), not from a refusal code.
// A page shows them with <RemedyLink :remedy="..." :reason="..." />.

/** Data transfer is off for the cluster. */
export const dataTransferRemedy: Remedy = {
  label: 'Turn it on in Settings, Data transfer',
  to: { name: 'settings', hash: '#settings-data-transfer' },
  op: 'updateClusterSettings',
  fix: { kind: 'setting', id: 'dataTransfer' },
}

/** A change that runs holds the table: the task is followed on the Tasks page. */
export const tasksRemedy: Remedy = {
  label: 'See the task',
  to: { name: 'tasks' },
  op: 'listTasks',
}

/** An extension of the database locks the action: the extensions of that database are reviewed on its Extensions tab. */
export function extensionsRemedy(database: string): Remedy {
  return {
    label: 'Review the extensions of this database',
    to: { name: 'database', params: { name: database }, query: { tab: 'extensions' } },
    op: 'removeDatabaseExtension',
  }
}

/** A database that SQL made is adopted from the Databases page, where the checks are shown. */
export const adoptRemedy: Remedy = {
  label: 'Adopt it from the Databases page',
  to: { name: 'databases' },
  op: 'adoptDatabase',
}

/** No database exists: the first one is made from the Databases page (it opens the dialog). */
export const createDatabaseRemedy: Remedy = {
  label: 'Create a database',
  to: { name: 'databases', query: { new: '1' } },
  op: 'createDatabase',
}

/** No database uses the ledger: a database's ledger is turned on in its settings. */
export const ledgerDatabaseRemedy: Remedy = {
  label: 'Open the databases and turn on the ledger of one',
  to: { name: 'databases' },
  op: 'updateDatabase',
}

/** The workbench, with a database chosen: where the first table is made with SQL. */
export function workbenchRemedy(database: string): Remedy {
  return {
    label: 'Open the query workbench for this database',
    to: { name: 'workbench', query: { db: database } },
    op: 'executeQuery',
  }
}

/** A tab of the Ledger page, for a step that is done there (a signing key, a target, a witness, the publication). */
export function ledgerTabRemedy(
  tab: 'signing' | 'publication' | 'anchoring' | 'witnesses',
  op: Remedy['op'],
  label: string,
  database = '',
): Remedy {
  return {
    label,
    to: { name: 'ledger', query: { ...(database ? { db: database } : {}), tab } },
    op,
  }
}
