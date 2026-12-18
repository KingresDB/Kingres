// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// What the person chose in "Switch backup on", kept by EnableBackupFlow while "Add a repository" is shown in
// its place, so that coming back finds every choice as it was and the new repository chosen.
import { reactive } from 'vue'

export interface EnableBackupDraft {
  form: {
    repositoryId: number | null
    mode: '' | 'aroundBackupsOnly' | 'interval'
    everyMinutes: number
    acknowledgeReload: boolean
  }
  /** one row per server: '' (the WAL is not on the shared device), 'level' or 'acknowledge' */
  wal: Record<string, { choice: '' | 'level' | 'acknowledge'; percent: number }>
}

export function newEnableBackupDraft(): EnableBackupDraft {
  return reactive({
    form: { repositoryId: null, mode: '', everyMinutes: 30, acknowledgeReload: false },
    wal: {},
  }) as EnableBackupDraft
}
