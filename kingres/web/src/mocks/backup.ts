// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co

// The mock of backup and restore (contract 0.42.0, phase 22): the feature is off, as on a cluster that never switched it on. The overview and the settings answer, every
// other operation answers 409 backup_disabled, which is what the real operations answer while the feature is off.

import type { components } from '@/api/schema'
import type { OperationId } from '@/api/operations.generated'
import { ok, problem, type Handler } from './http'

type S = components['schemas']

const settings: S['BackupSettings'] = {
  archive: {
    compression: 'gzip',
    compressionLevel: 3,
    pushParallelism: 2,
    autoAbandonAtPercentOfWalDisk: 0,
    helperDeadlineSeconds: 120,
    timeoutSeconds: 300,
  },
  alerts: { noVerifiedBackupDays: 0, keySheetDays: 90 },
  backup: {
    fallbackToFull: true,
    switchWalSeconds: 30,
    endSegmentDeadlineSeconds: 900,
    source: 'standbyPreferred',
  },
}

const disabled: Handler = () => {
  throw problem('backup_disabled')
}

export function backupHandlers(): Partial<Record<OperationId, Handler>> {
  return {
    getBackupOverview: () => ok({ enabled: false, paused: false } satisfies S['BackupOverview']),
    getBackupSettings: () => ok(settings),
    updateBackupSettings: () => ok(settings),
    listBackupRepositories: disabled,
    createBackupRepository: disabled,
    getBackupRepository: disabled,
    probeBackupRepository: disabled,
    expireBackups: disabled,
    getBackupArchive: disabled,
    listBackupLineages: disabled,
    listBackups: disabled,
    getBackup: disabled,
    startBackupRun: disabled,
    verifyBackup: disabled,
    listBackupSchedules: disabled,
    createBackupSchedule: disabled,
    getBackupSchedule: disabled,
    updateBackupSchedule: disabled,
    deleteBackupSchedule: disabled,
  }
}
