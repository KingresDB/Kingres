// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Remedies of the area: Backup, mirrors (CDC), live transfers, warm-up, tasks, alerts and logs. Each entry is the step that a refusal
// with that problem code needs first, and the page (tab) where the step is taken.
import type { RemedyMap } from './types'

const backup = (tab?: string) => ({ name: 'backup', ...(tab ? { query: { tab } } : {}) })

export const operationsRemedies: RemedyMap = {
  // Backup: the feature, then a repository that is ready and holds its keys, then the backups.
  backup_disabled: {
    label: 'Switch backup on',
    to: backup(),
    op: 'enableBackup',
    fix: { kind: 'dialog', id: 'enableBackup' },
  },
  repository_unreachable: {
    label: 'Probe the repository',
    to: backup('repositories'),
    op: 'probeBackupRepository',
  },
  backup_archive_waiting: {
    label: 'Restart the instances that wait',
    to: backup(),
    op: 'restartPendingInstances',
  },
  repository_full: {
    label: 'Expire old backups',
    to: backup('repositories'),
    op: 'expireBackups',
  },
  credentials_missing: {
    label: 'Set the keys of the repository',
    to: backup('repositories'),
    op: 'setBackupRepositoryCredentials',
  },
  key_sheet_unchecked: {
    label: 'Check the key of the repository',
    to: backup('repositories'),
    op: 'checkBackupKey',
  },
  key_check_failed: {
    label: 'Check the key of the repository',
    to: backup('repositories'),
    op: 'checkBackupKey',
  },
  archive_gap: { label: 'Take a full backup', to: backup('backups'), op: 'startBackupRun' },
  backup_setting_conflict: {
    label: 'Change the settings of backup',
    to: backup('settings'),
    op: 'updateBackupSettings',
  },
  restore_in_progress: { label: 'Open the restore', to: backup('restore'), op: 'listRestores' },
  // Warm-up: the master switch, the part, the database.
  warmup_disabled: {
    label: 'Switch Warm-up on',
    to: { name: 'warmup' },
    op: 'updateWarmupSettings',
    fix: { kind: 'setting', id: 'warmup' },
  },
  warmup_database_off: {
    label: 'Switch Warm-up on for the database',
    to: { name: 'warmup', query: { tab: 'databases' } },
    op: 'setWarmupDatabase',
  },
  // Mirrors: the switch, the packages and drivers on the servers.
  cdc_disabled: {
    label: 'Turn on mirroring',
    to: { name: 'mirrors' },
    op: 'updateClusterSettings',
    fix: { kind: 'setting', id: 'cdc' },
  },
  package_missing: {
    label: 'See which servers lack the package',
    to: { name: 'mirrors' },
    op: 'listCdcServers',
  },
  driver_missing: {
    label: 'See which servers lack the driver',
    to: { name: 'mirrors' },
    op: 'listCdcServers',
  },
  // Live transfer and data transfer: their switches are on the Settings page.
  live_transfer_disabled: {
    label: 'Allow the live transfer',
    to: { name: 'settings', hash: '#settings-live-transfer' },
    op: 'updateClusterSettings',
    fix: { kind: 'setting', id: 'liveTransfer' },
  },
}
