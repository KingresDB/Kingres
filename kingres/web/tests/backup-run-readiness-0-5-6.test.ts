// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Issue 114: a backup run is not offered while an instance still waits for the archive restart. The overview says it as runReadiness, the run button of the Backups tab is
// disabled with the reason and a link to the restart card, and the server refuses the run with 409 backup_archive_waiting.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor } from '@testing-library/vue'
import { createPinia } from 'pinia'
import { endpoints } from '@/api/endpoints'
import { ApiError } from '@/api/problem'
import { getState } from '@/mocks/http'
import { setBackupRestartPending } from '@/mocks/backup'
import { applySwitches } from '@/mocks/switches'
import { ok } from './schema-check'
import { renderApp, signInAs } from './helpers'

beforeEach(() => {
  applySwitches(new URLSearchParams('backup=on'), getState())
})

describe('the readiness of a backup run while archiving waits for a restart', () => {
  it('the overview says why a run cannot start and the run is refused with the instances', async () => {
    setBackupRestartPending(true)
    await signInAs(createPinia())
    const o = await endpoints.getBackupOverview()
    ok(o, 'BackupOverview')
    expect(o.runReadiness?.ready).toBe(false)
    expect(o.runReadiness?.reason).toBe('archiveWaitingForRestart')
    expect(o.runReadiness?.instances.length).toBeGreaterThan(0)
    const error = await endpoints.startBackupRun({ kind: 'full' }).then(
      () => null,
      (e: unknown) => e,
    )
    expect(error).toBeInstanceOf(ApiError)
    expect((error as ApiError).code).toBe('backup_archive_waiting')
  })

  it('the run button is disabled with the reason and leads to the restart card', async () => {
    setBackupRestartPending(true)
    await renderApp('/backup?tab=backups')
    const run = await screen.findByTestId('run-backup')
    await waitFor(() => expect(run).toHaveAttribute('aria-disabled', 'true'))
    expect(run).toHaveAttribute('title', expect.stringMatching(/waiting for a restart/i))
    const needs = await screen.findByTestId('backup-needs')
    expect(needs).toHaveTextContent(/waiting for a restart/i)
    expect(needs.querySelector('a')).not.toBeNull()
  })

  it('after the restart a run is ready and starts', async () => {
    setBackupRestartPending(false)
    await signInAs(createPinia())
    const o = await endpoints.getBackupOverview()
    ok(o, 'BackupOverview')
    expect(o.runReadiness?.ready).toBe(true)
    const task = await endpoints.startBackupRun({ kind: 'full' })
    expect(task.kind).toBe('backup.run')
  })
})
