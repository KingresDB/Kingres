// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The snapshots of a database (contract 0.50.0, phase 23) against the mock API and the Snapshots tab: the five operations follow the contract and the server (the part must
// be on to take one, the closure is acknowledged, the count limit is 409, a delete is confirmed with the label), and the tab lists, takes, changes and deletes.
import { beforeEach, describe, expect, it } from 'vitest'
import { createPinia } from 'pinia'
import { endpoints } from '@/api/endpoints'
import { auditActions, operations } from '@/api/operations.generated'
import { mockConfig } from '@/mocks/state'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { renderApp, signInAs } from './helpers'

const enable = async (extra: { maxPerDatabase?: number } = {}) =>
  endpoints.updateCloneSnapshotSettings({ databaseSnapshots: { enabled: true, ...extra } })
const body = { label: 'before-release', acknowledgeClosure: true, expectedClosedSecondsMax: 10 }
const finished = (id: number) =>
  waitFor(async () => expect((await endpoints.getTask(id)).state).toBe('done'), { timeout: 30_000 })

describe('the snapshot operations are in the contract', () => {
  it('has the roles and the audit actions', () => {
    expect(operations.listDatabaseSnapshots.role).toBe('kingres_readonly')
    expect(operations.getDatabaseSnapshot.role).toBe('kingres_readonly')
    for (const op of [
      'createDatabaseSnapshot',
      'updateDatabaseSnapshot',
      'deleteDatabaseSnapshot',
    ] as const) {
      expect(operations[op].role).toBe('kingres_admin')
      expect(auditActions).toContain(op)
    }
    expect(operations.createDatabaseSnapshot.path).toBe('/databases/{databaseName}/snapshots')
    expect(operations.deleteDatabaseSnapshot.path).toBe(
      '/databases/{databaseName}/snapshots/{snapshotId}',
    )
  })
})

describe('the snapshot operations on the mock API', () => {
  beforeEach(async () => {
    await signInAs(createPinia())
    mockConfig.taskDurationMs = 60
  })

  it('refuses a snapshot while the part is off and for a bad request, lists with the part off', async () => {
    await expect(endpoints.createDatabaseSnapshot('shop', body)).rejects.toMatchObject({
      code: 'clone_snapshot_disabled',
    })
    expect((await endpoints.listDatabaseSnapshots('shop')).items).toEqual([])
    await enable()
    await expect(endpoints.createDatabaseSnapshot('nothere', body)).rejects.toMatchObject({
      code: 'not_found',
    })
    await expect(
      endpoints.createDatabaseSnapshot('shop', { ...body, acknowledgeClosure: false }),
    ).rejects.toMatchObject({ code: 'validation_failed' })
    await expect(
      endpoints.createDatabaseSnapshot('shop', { ...body, label: 'x'.repeat(81) }),
    ).rejects.toMatchObject({ code: 'validation_failed' })
    await expect(endpoints.listDatabaseSnapshots('nothere')).rejects.toMatchObject({
      code: 'not_found',
    })
  })

  it('takes a snapshot: the task, then the snapshot in the list and by id; nothing expires by default', async () => {
    await enable()
    const t = await endpoints.createDatabaseSnapshot('shop', body)
    expect(t.kind).toBe('database.snapshot.create')
    expect(t.subject).toEqual({ type: 'database', id: 'shop' })
    expect(t.progress.steps).toHaveLength(8)
    await finished(t.id)
    const list = await endpoints.listDatabaseSnapshots('shop')
    expect(list.items).toHaveLength(1)
    const s = list.items[0]!
    expect(s).toMatchObject({
      label: 'before-release',
      state: 'ready',
      kind: 'manual',
      expiresAt: null,
    })
    expect(list.limits).toMatchObject({ count: 1, maxPerDatabase: 5 })
    expect(await endpoints.getDatabaseSnapshot('shop', s.id)).toMatchObject({ id: s.id })
    await expect(endpoints.getDatabaseSnapshot('shop', 9999)).rejects.toMatchObject({
      code: 'not_found',
    })
  })

  it('gives a date only when the request asks for one', async () => {
    await enable()
    const t = await endpoints.createDatabaseSnapshot('shop', { ...body, expireAfterDays: 30 })
    await finished(t.id)
    const s = (await endpoints.listDatabaseSnapshots('shop')).items[0]!
    expect(s.expiresAt).not.toBeNull()
    const days = (Date.parse(s.expiresAt!) - Date.now()) / 86_400_000
    expect(days).toBeGreaterThan(29)
    expect(days).toBeLessThan(31)
  })

  it('refuses the snapshot over the limit of the count with 409 snapshot_limit', async () => {
    await enable({ maxPerDatabase: 1 })
    await finished((await endpoints.createDatabaseSnapshot('shop', body)).id)
    await expect(endpoints.createDatabaseSnapshot('shop', body)).rejects.toMatchObject({
      code: 'snapshot_limit',
    })
  })

  it('changes the label and the expiry, and null clears the date', async () => {
    await enable()
    await finished((await endpoints.createDatabaseSnapshot('shop', body)).id)
    const s = (await endpoints.listDatabaseSnapshots('shop')).items[0]!
    const when = '2027-03-01T00:00:00.000Z'
    const a = await endpoints.updateDatabaseSnapshot('shop', s.id, {
      label: 'renamed',
      expiresAt: when,
    })
    expect(a).toMatchObject({ label: 'renamed', expiresAt: when })
    const b = await endpoints.updateDatabaseSnapshot('shop', s.id, { note: 'n' })
    expect(b).toMatchObject({ label: 'renamed', note: 'n', expiresAt: when })
    const c = await endpoints.updateDatabaseSnapshot('shop', s.id, { expiresAt: null })
    expect(c.expiresAt).toBeNull()
    await expect(endpoints.updateDatabaseSnapshot('shop', s.id, {})).rejects.toMatchObject({
      code: 'validation_failed',
    })
  })

  it('deletes with the label as the confirmation, with the part off too', async () => {
    await enable()
    await finished((await endpoints.createDatabaseSnapshot('shop', body)).id)
    const s = (await endpoints.listDatabaseSnapshots('shop')).items[0]!
    await endpoints.updateCloneSnapshotSettings({ databaseSnapshots: { enabled: false } })
    await expect(endpoints.deleteDatabaseSnapshot('shop', s.id, 'wrong')).rejects.toMatchObject({
      code: 'validation_failed',
    })
    const t = await endpoints.deleteDatabaseSnapshot('shop', s.id, 'before-release')
    expect(t.kind).toBe('database.snapshot.delete')
    expect(t.subject).toEqual({ type: 'snapshot', id: `db:${s.id}` })
    await finished(t.id)
    expect((await endpoints.listDatabaseSnapshots('shop')).items).toEqual([])
  })

  it('plans a snapshot against the switch of the snapshots and not the one of clone', async () => {
    await expect(endpoints.getDatabaseClonePlan('shop', { for: 'snapshot' })).rejects.toMatchObject(
      {
        code: 'clone_snapshot_disabled',
      },
    )
    await enable()
    const p = await endpoints.getDatabaseClonePlan('shop', { for: 'snapshot' })
    expect(p.closure.willClose).toBe(true)
  })
})

describe('the Snapshots tab', () => {
  it('says that a snapshot is not a backup and that the part is off, and lists nothing to take', async () => {
    await renderApp('/databases/shop?tab=snapshots')
    expect(await screen.findByTestId('snapshots-not-backup')).toHaveTextContent(/not a backup/i)
    expect(await screen.findByTestId('snapshots-off')).toBeInTheDocument()
    expect(screen.queryByTestId('snapshot-take')).toBeNull()
  })

  it('takes a snapshot after a plan, lists it, and deletes it with the typed label', async () => {
    mockConfig.taskDurationMs = 60
    const user = userEvent.setup()
    await renderApp('/databases/shop?tab=snapshots')
    await enable()
    await user.click(await screen.findByTestId('snapshot-plan-button'))
    await screen.findByTestId('snapshot-start')
    const button = screen.getByTestId('snapshot-start-button')
    await user.type(screen.getByTestId('snapshot-label'), 'weekly')
    expect(button).toHaveAttribute('aria-disabled', 'true')
    await user.click(screen.getByTestId('snapshot-ack'))
    await waitFor(() => expect(button).not.toHaveAttribute('aria-disabled', 'true'))
    await user.click(button)
    expect(await screen.findByTestId('snapshot-started')).toHaveTextContent(/takes the snapshot/i)
    const row = await screen.findByTestId('snapshot-1', {}, { timeout: 30_000 })
    expect(row).toHaveTextContent('weekly')
    expect(row).toHaveTextContent('Never')
    await user.click(screen.getByTestId('snapshot-delete-1'))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByRole('textbox'), 'weekly')
    await user.click(within(dialog).getByRole('button', { name: 'Delete the snapshot' }))
    await waitFor(() => expect(screen.queryByTestId('snapshot-1')).toBeNull(), { timeout: 30_000 })
    expect(await screen.findByTestId('snapshots-empty')).toBeInTheDocument()
  })
})

describe('going back to a snapshot on the mock API', () => {
  beforeEach(async () => {
    await signInAs(createPinia())
    mockConfig.taskDurationMs = 60
  })
  const take = async (label: string) => {
    await finished((await endpoints.createDatabaseSnapshot('shop', { ...body, label })).id)
    return (await endpoints.listDatabaseSnapshots('shop')).items.find((x) => x.label === label)!
  }

  it('has the operations, the roles and the audit action', () => {
    expect(operations.getDatabaseSnapshotGoBackPlan.role).toBe('kingres_ops')
    expect(operations.revertDatabaseToSnapshot.role).toBe('kingres_admin')
    expect(auditActions).toContain('revertDatabaseToSnapshot')
  })

  it('plans the three methods side by side, none preselected, with the kept state that never expires', async () => {
    await enable()
    const s = await take('one')
    const p = await endpoints.getDatabaseSnapshotGoBackPlan('shop', s.id)
    expect(p.methods.map((m) => m.method)).toEqual(['swap', 'copy', 'copyOpen'])
    expect(p.methods.map((m) => m.snapshotAfter)).toEqual(['consumed', 'kept', 'kept'])
    expect(p.keptAs.expiresAt).toBeNull()
    expect(p.methods.every((m) => m.text.length > 0 && m.available)).toBe(true)
    expect(p.lost.length).toBeGreaterThan(0)
  })

  it('refuses a request without a method or with the wrong name, and a copy at the count limit but not a swap', async () => {
    await enable({ maxPerDatabase: 1 })
    const s = await take('one')
    await expect(
      endpoints.revertDatabaseToSnapshot('shop', s.id, { confirm: 'shop' } as never),
    ).rejects.toMatchObject({ code: 'validation_failed' })
    await expect(
      endpoints.revertDatabaseToSnapshot('shop', s.id, { method: 'swap', confirm: 'shopp' }),
    ).rejects.toMatchObject({ code: 'validation_failed' })
    await expect(
      endpoints.revertDatabaseToSnapshot('shop', s.id, { method: 'copy', confirm: 'shop' }),
    ).rejects.toMatchObject({ code: 'snapshot_limit' })
    const t = await endpoints.revertDatabaseToSnapshot('shop', s.id, {
      method: 'swap',
      confirm: 'shop',
    })
    expect(t.kind).toBe('database.snapshot.revert')
    expect(t.subject).toEqual({ type: 'database', id: 'shop' })
    await finished(t.id)
    // The snapshot is consumed and the kept state, which has no date, takes its place.
    const items = (await endpoints.listDatabaseSnapshots('shop')).items
    expect(items).toHaveLength(1)
    expect(items[0]).toMatchObject({ kind: 'beforeGoBack', state: 'ready', expiresAt: null })
  })

  it('keeps the snapshot after copy and adds the kept state', async () => {
    await enable()
    const s = await take('one')
    await finished(
      (await endpoints.revertDatabaseToSnapshot('shop', s.id, { method: 'copy', confirm: 'shop' }))
        .id,
    )
    const items = (await endpoints.listDatabaseSnapshots('shop')).items
    expect(items.map((x) => x.kind).sort()).toEqual(['beforeGoBack', 'manual'])
  })
})

describe('the going back panel of the Snapshots tab', () => {
  it('offers the three methods with none chosen and goes back only after a method and the typed name', async () => {
    mockConfig.taskDurationMs = 60
    const user = userEvent.setup()
    await renderApp('/databases/shop?tab=snapshots')
    await enable()
    await finished((await endpoints.createDatabaseSnapshot('shop', body)).id)
    await user.click(await screen.findByTestId('snapshot-goback-1', {}, { timeout: 30_000 }))
    await screen.findByTestId('goback-methods')
    for (const m of ['swap', 'copy', 'copyOpen'])
      expect(screen.getByTestId(`goback-method-${m}`)).toBeInTheDocument()
    expect(screen.queryByTestId('goback-confirm')).toBeNull()
    for (const r of screen.getAllByRole('radio')) expect(r).not.toBeChecked()
    await user.click(within(screen.getByTestId('goback-method-copyOpen')).getByRole('radio'))
    expect(await screen.findByTestId('goback-text')).toHaveTextContent(
      /while the database stays in use/i,
    )
    const start = screen.getByTestId('goback-start')
    expect(start).toHaveAttribute('aria-disabled', 'true')
    await user.type(screen.getByTestId('goback-name'), 'shop')
    await waitFor(() => expect(start).not.toHaveAttribute('aria-disabled', 'true'))
    await user.click(start)
    expect(await screen.findByTestId('goback-started')).toBeInTheDocument()
    expect(await screen.findByTestId('snapshot-kept-2', {}, { timeout: 30_000 })).toHaveTextContent(
      /kept since/i,
    )
  })
})

describe('the orphan snapshots', () => {
  it('lists the snapshots of a database that is gone, refuses a going back, and deletes them from the Databases page', async () => {
    mockConfig.taskDurationMs = 60
    const user = userEvent.setup()
    await renderApp('/databases')
    await enable()
    expect(operations.listOrphanDatabaseSnapshots.role).toBe('kingres_readonly')
    expect((await endpoints.listOrphanDatabaseSnapshots()).items).toEqual([])
    await finished((await endpoints.createDatabaseSnapshot('shop', body)).id)
    // While the database exists its snapshots are not orphans.
    expect((await endpoints.listOrphanDatabaseSnapshots()).items).toEqual([])
    await finished((await endpoints.dropDatabase('shop')).id)
    const orphans = (await endpoints.listOrphanDatabaseSnapshots()).items
    expect(orphans).toHaveLength(1)
    expect(orphans[0]).toMatchObject({
      databaseName: 'shop',
      canGoBack: false,
      cannotGoBackBecause: ['database_gone'],
    })
    const section = await screen.findByTestId('orphan-snapshots', {}, { timeout: 30_000 })
    expect(within(section).getByText('Orphan snapshots')).toBeInTheDocument()
    await user.click(await screen.findByTestId(`orphan-delete-${orphans[0]!.id}`))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByRole('textbox'), 'before-release')
    await user.click(within(dialog).getByRole('button', { name: 'Delete the snapshot' }))
    await waitFor(() => expect(screen.queryByTestId('orphan-snapshots')).toBeNull(), {
      timeout: 30_000,
    })
    expect((await endpoints.listOrphanDatabaseSnapshots()).items).toEqual([])
  })
})

describe('a clone from a snapshot (design 12.5)', () => {
  const enableClone = async () =>
    endpoints.updateCloneSnapshotSettings({
      clone: { enabled: true },
      databaseSnapshots: { enabled: true },
    })

  it('has the operation, the role and the audit action', () => {
    expect(operations.cloneDatabaseFromSnapshot.role).toBe('kingres_admin')
    expect(operations.cloneDatabaseFromSnapshot.path).toBe(
      '/databases/{databaseName}/snapshots/{snapshotId}/clone',
    )
    expect(auditActions).toContain('cloneDatabaseFromSnapshot')
  })

  it('is refused while clone is off, for an unknown snapshot, a bad name and a name that is taken, and needs no confirmation of a closure', async () => {
    await signInAs(createPinia())
    mockConfig.taskDurationMs = 60
    await enable()
    const s = await endpoints.createDatabaseSnapshot('shop', body)
    await finished(s.id)
    const snap = (await endpoints.listDatabaseSnapshots('shop')).items[0]!
    await expect(
      endpoints.cloneDatabaseFromSnapshot('shop', snap.id, { name: 'shop_then' }),
    ).rejects.toMatchObject({ code: 'clone_snapshot_disabled' })
    await enableClone()
    await expect(
      endpoints.cloneDatabaseFromSnapshot('shop', 999, { name: 'shop_then' }),
    ).rejects.toMatchObject({ code: 'not_found' })
    await expect(
      endpoints.cloneDatabaseFromSnapshot('shop', snap.id, { name: 'kingres_clone_1_x' }),
    ).rejects.toMatchObject({ code: 'validation_failed' })
    await expect(
      endpoints.cloneDatabaseFromSnapshot('shop', snap.id, { name: 'shop' }),
    ).rejects.toMatchObject({ code: 'already_exists' })
    const t = await endpoints.cloneDatabaseFromSnapshot('shop', snap.id, {
      name: 'shop_then',
      mode: 'structure',
    })
    expect(t.kind).toBe('database.clone')
    expect(t.subject).toEqual({ type: 'database', id: 'shop_then' })
    await finished(t.id)
    expect((await endpoints.listDatabases()).items.map((d) => d.name)).toContain('shop_then')
  })

  it('offers the clone in the Snapshots tab and starts it with the name', async () => {
    mockConfig.taskDurationMs = 60
    const user = userEvent.setup()
    await renderApp('/databases/shop?tab=snapshots')
    await enableClone()
    await finished((await endpoints.createDatabaseSnapshot('shop', body)).id)
    await user.click(await screen.findByTestId('snapshot-clone-1', {}, { timeout: 30_000 }))
    const start = await screen.findByTestId('sclone-start')
    expect(start).toHaveAttribute('aria-disabled', 'true')
    await user.type(screen.getByTestId('sclone-name'), 'shop_then')
    await waitFor(() => expect(start).not.toHaveAttribute('aria-disabled', 'true'))
    await user.click(start)
    expect(await screen.findByTestId('sclone-started')).toBeInTheDocument()
  })
})
