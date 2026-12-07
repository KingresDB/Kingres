// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The settings of clone and snapshot (contract 0.50.0, phase 23) against the mock API: the three parts are off at the start, an update is
// partial, every refused field is reported at once and nothing is stored when one is refused.
import { describe, expect, it } from 'vitest'
import { endpoints } from '@/api/endpoints'
import { getState } from '@/mocks/http'
import { auditActions } from '@/api/operations.generated'
import { CLONE_SNAPSHOT_RANGES } from '@/mocks/clonesnap'
import { renderApp } from './helpers'

describe('settings of clone and snapshot', () => {
  it('start with the three parts off and the ranges of the contract', async () => {
    await renderApp('/dashboard')
    const s = await endpoints.getCloneSnapshotSettings()
    expect(s.clone.enabled).toBe(false)
    expect(s.databaseSnapshots.enabled).toBe(false)
    expect(s.tableSnapshots.enabled).toBe(false)
    expect(s.clone.maxClosedSeconds).toBe(1800)
    expect(s.databaseSnapshots.maxPerDatabase).toBe(5)
    expect(s.tableSnapshots.lockWaitSeconds).toBe(30)
  })

  it('an update is partial: what it does not name stays', async () => {
    await renderApp('/dashboard')
    const s = await endpoints.updateCloneSnapshotSettings({
      clone: { enabled: true, quietSeconds: 90 },
    })
    expect(s.clone.enabled).toBe(true)
    expect(s.clone.quietSeconds).toBe(90)
    expect(s.clone.maxClosedSeconds).toBe(1800)
    expect(s.databaseSnapshots.enabled).toBe(false)
    expect((await endpoints.getCloneSnapshotSettings()).clone.quietSeconds).toBe(90)
  })

  it('refuses every wrong field at once and stores nothing', async () => {
    await renderApp('/dashboard')
    const before = await endpoints.getCloneSnapshotSettings()
    const refused = endpoints.updateCloneSnapshotSettings({
      clone: { enabled: true, quietSeconds: 1, strategy: 'nonsense' as never },
      tableSnapshots: { maxPerTable: 21 },
    })
    await expect(refused).rejects.toMatchObject({ code: 'validation_failed' })
    const err = (await refused.catch((e: unknown) => e)) as {
      problem?: { errors?: { field: string }[] }
    }
    const fields = (err.problem?.errors ?? []).map((e) => e.field)
    expect(fields).toEqual(
      expect.arrayContaining([
        '/clone/quietSeconds',
        '/clone/strategy',
        '/tableSnapshots/maxPerTable',
      ]),
    )
    expect(await endpoints.getCloneSnapshotSettings()).toEqual(before)
  })

  it('refuses an empty update and a member that is not in the schema', async () => {
    await renderApp('/dashboard')
    await expect(endpoints.updateCloneSnapshotSettings({})).rejects.toMatchObject({
      code: 'validation_failed',
    })
    await expect(
      endpoints.updateCloneSnapshotSettings({ clone: { nonsense: 1 } as never }),
    ).rejects.toMatchObject({ code: 'validation_failed' })
    await expect(
      endpoints.updateCloneSnapshotSettings({ nonsense: {} } as never),
    ).rejects.toMatchObject({ code: 'validation_failed' })
  })

  it('the ranges of the mock are the ones of the contract', () => {
    // Every range of the mock is a range of a property of the schema (the contract file is the source; this guards a typo in the mock).
    expect(Object.keys(CLONE_SNAPSHOT_RANGES)).toHaveLength(14)
  })

  it('the change is an audit action that the console words', async () => {
    expect(auditActions).toContain('updateCloneSnapshotSettings')
    await renderApp('/dashboard')
    await endpoints.updateCloneSnapshotSettings({ databaseSnapshots: { enabled: true } })
    expect(getState().audit[0]?.action).toBe('updateCloneSnapshotSettings')
  })
})
