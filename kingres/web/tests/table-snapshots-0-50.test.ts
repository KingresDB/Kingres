// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The snapshots of a table (contract 0.50.0, phase 23) against the mock API and the panel of the table page: the six operations follow the contract and the server (the part must
// be on to plan or take one, only an ordinary table, the limits are 409, a delete is confirmed with the label), and the panel lists, plans, takes, changes and deletes.
import { beforeEach, describe, expect, it } from 'vitest'
import { createPinia } from 'pinia'
import { endpoints } from '@/api/endpoints'
import { auditActions, operations } from '@/api/operations.generated'
import { getState } from '@/mocks/http'
import { seedTimeseries } from '@/mocks/analytics'
import { seedPartitioned } from '@/mocks/tables'
import { mockConfig } from '@/mocks/state'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { renderApp, signInAs } from './helpers'

const enable = async (extra: { maxPerTable?: number } = {}) =>
  endpoints.updateCloneSnapshotSettings({ tableSnapshots: { enabled: true, ...extra } })
const finished = (id: number) =>
  waitFor(async () => expect((await endpoints.getTask(id)).state).toBe('done'), { timeout: 30_000 })

// The tables of the mock cluster: one that is not distributed, and one that is.
const db = 'shop'
const ordinary = async (): Promise<{ schema: string; name: string }> => ({
  schema: 'public',
  name: 'notes',
})
const distributed = async (): Promise<{ schema: string; name: string }> => ({
  schema: 'public',
  name: 'customers',
})

describe('the operations of the snapshots of a table are in the contract', () => {
  it('has the roles, the paths, the task kinds and the audit actions', () => {
    expect(operations.listTableSnapshots.role).toBe('kingres_readonly')
    expect(operations.getTableSnapshot.role).toBe('kingres_readonly')
    expect(operations.getTableSnapshotPlan.role).toBe('kingres_ops')
    for (const op of [
      'createTableSnapshot',
      'updateTableSnapshot',
      'deleteTableSnapshot',
    ] as const) {
      expect(operations[op].role).toBe('kingres_admin')
      expect(auditActions).toContain(op)
    }
    expect(operations.getTableSnapshotPlan.path).toBe(
      '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/snapshots/plan',
    )
  })
})

describe('the snapshots of a table on the mock API', () => {
  beforeEach(async () => {
    await signInAs(createPinia())
    mockConfig.taskDurationMs = 60
  })

  it('refuses a plan and a snapshot while the part is off, and lists with it off', async () => {
    const t = await ordinary()
    await expect(endpoints.getTableSnapshotPlan(db, t.schema, t.name)).rejects.toMatchObject({
      code: 'clone_snapshot_disabled',
    })
    await expect(endpoints.createTableSnapshot(db, t.schema, t.name, {})).rejects.toMatchObject({
      code: 'clone_snapshot_disabled',
    })
    expect((await endpoints.listTableSnapshots(db, t.schema, t.name)).items).toEqual([])
  })

  it('plans, takes, lists, changes and deletes a snapshot of an ordinary table', async () => {
    await enable()
    const t = await ordinary()
    const plan = await endpoints.getTableSnapshotPlan(db, t.schema, t.name)
    expect(plan).toMatchObject({ tableClass: 'ordinary', cut: 'statement', refusals: [] })
    const task = await endpoints.createTableSnapshot(db, t.schema, t.name, { label: 'before' })
    expect(task.kind).toBe('table.snapshot.create')
    expect(task.subject).toEqual({ type: 'table', id: `${db}/${t.schema}.${t.name}` })
    await finished(task.id)
    const list = await endpoints.listTableSnapshots(db, t.schema, t.name)
    expect(list.items).toHaveLength(1)
    const s = list.items[0]!
    expect(s).toMatchObject({
      label: 'before',
      state: 'ready',
      tableClass: 'ordinary',
      expiresAt: null,
    })
    expect(list.limits.count).toBe(1)
    const changed = await endpoints.updateTableSnapshot(db, t.schema, t.name, s.id, {
      label: 'renamed',
      expiresAt: '2027-03-01T00:00:00Z',
    })
    expect(changed).toMatchObject({ label: 'renamed', expiresAt: '2027-03-01T00:00:00Z' })
    await expect(
      endpoints.updateTableSnapshot(db, t.schema, t.name, s.id, {} as never),
    ).rejects.toMatchObject({ code: 'validation_failed' })
    await expect(
      endpoints.deleteTableSnapshot(db, t.schema, t.name, s.id, 'wrong'),
    ).rejects.toMatchObject({ code: 'validation_failed' })
    // A delete is allowed with the part off.
    await endpoints.updateCloneSnapshotSettings({ tableSnapshots: { enabled: false } })
    const del = await endpoints.deleteTableSnapshot(db, t.schema, t.name, s.id, 'renamed')
    expect(del.kind).toBe('table.snapshot.delete')
    expect(del.subject).toEqual({ type: 'snapshot', id: `table:${s.id}` })
    await finished(del.id)
    expect((await endpoints.listTableSnapshots(db, t.schema, t.name)).items).toEqual([])
  })

  it('refuses a ledger table and the second snapshot over the limit', async () => {
    await enable({ maxPerTable: 1 })
    await expect(endpoints.createTableSnapshot(db, 'public', 'orders', {})).rejects.toMatchObject({
      code: 'table_is_ledger',
    })
    const t = await ordinary()
    await finished((await endpoints.createTableSnapshot(db, t.schema, t.name, {})).id)
    await expect(endpoints.createTableSnapshot(db, t.schema, t.name, {})).rejects.toMatchObject({
      code: 'snapshot_limit',
    })
    await expect(endpoints.getTableSnapshot(db, t.schema, t.name, 99999)).rejects.toMatchObject({
      code: 'not_found',
    })
  })
})

describe('the cluster classes of table, and the structure operations beside snapshots', () => {
  beforeEach(async () => {
    await signInAs(createPinia())
    mockConfig.taskDurationMs = 60
    await enable()
  })

  it('plans a distributed table with the barrier cut and a reference table with the statement', async () => {
    const d = await distributed()
    const plan = await endpoints.getTableSnapshotPlan(db, d.schema, d.name)
    expect(plan.tableClass).toBe('distributed')
    expect(plan.cut).toBe('barrier')
    expect(plan.refusals).toEqual([])
    const ref = await endpoints.getTableSnapshotPlan(db, 'public', 'countries')
    expect(ref.tableClass).toBe('reference')
    expect(ref.cut).toBe('statement')
    const task = await endpoints.createTableSnapshot(db, d.schema, d.name, { label: 'cut' })
    await finished(task.id)
    const s = (await endpoints.listTableSnapshots(db, d.schema, d.name)).items[0]
    expect(s?.tableClass).toBe('distributed')
  })

  it('counts the snapshots on the table, refuses the structure operations, and deletes them on request', async () => {
    const d = await ordinary()
    expect((await endpoints.getTable(db, d.schema, d.name)).snapshotCount).toBeUndefined()
    await finished((await endpoints.createTableSnapshot(db, d.schema, d.name, {})).id)
    expect((await endpoints.getTable(db, d.schema, d.name)).snapshotCount).toBe(1)
    const request = { method: 'reference' as const }
    await expect(endpoints.distributeTable(db, d.schema, d.name, request)).rejects.toMatchObject({
      code: 'table_has_snapshots',
    })
    await expect(
      endpoints.alterTableDistribution(db, d.schema, d.name, { bucketCount: 256 }),
    ).rejects.toMatchObject({ code: 'table_has_snapshots' })
    const t = await endpoints.distributeTable(db, d.schema, d.name, {
      ...request,
      deleteSnapshots: true,
    })
    expect(t.kind).toBe('table.distribute')
    expect((await endpoints.listTableSnapshots(db, d.schema, d.name)).items).toEqual([])
    expect((await endpoints.getTable(db, d.schema, d.name)).snapshotCount).toBeUndefined()
  })
})

describe('the snapshots panel of the table page', () => {
  it('says that a snapshot is not a backup and that the part is off', async () => {
    const t = await ordinary()
    await renderApp(`/databases/${db}/tables/${t.schema}/${t.name}`)
    expect(await screen.findByTestId('tsnap-not-backup')).toHaveTextContent(/not a backup/i)
    expect(await screen.findByTestId('tsnap-off')).toBeInTheDocument()
    expect(screen.queryByTestId('tsnap-take')).toBeNull()
  })

  it('plans, takes a snapshot, lists it and deletes it with the typed label', async () => {
    mockConfig.taskDurationMs = 60
    const user = userEvent.setup()
    const t = await ordinary()
    await renderApp(`/databases/${db}/tables/${t.schema}/${t.name}`)
    await enable()
    await user.click(await screen.findByTestId('tsnap-plan-button', {}, { timeout: 30_000 }))
    await screen.findByTestId('tsnap-start')
    await user.type(screen.getByTestId('tsnap-label'), 'weekly')
    await user.click(screen.getByTestId('tsnap-start-button'))
    expect(await screen.findByTestId('tsnap-started')).toHaveTextContent(/takes the snapshot/i)
    const row = await screen.findByTestId('tsnap-1', {}, { timeout: 30_000 })
    expect(row).toHaveTextContent('weekly')
    expect(row).toHaveTextContent('Never')
    await user.click(screen.getByTestId('tsnap-delete-1'))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByRole('textbox'), 'weekly')
    await user.click(within(dialog).getByRole('button', { name: 'Delete the snapshot' }))
    await waitFor(() => expect(screen.queryByTestId('tsnap-1')).toBeNull(), { timeout: 30_000 })
    expect(await screen.findByTestId('tsnap-empty')).toBeInTheDocument()
  })
})

describe('going back to a snapshot of a table (design 15)', () => {
  it('is in the contract with its roles, its paths, its task kind and its audit action', () => {
    expect(operations.getTableSnapshotGoBackPlan.role).toBe('kingres_ops')
    expect(operations.revertTableToSnapshot.role).toBe('kingres_admin')
    expect(auditActions).toContain('revertTableToSnapshot')
    expect(operations.revertTableToSnapshot.path).toBe(
      '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/snapshots/{snapshotId}/go-back',
    )
    expect(operations.getTableSnapshotGoBackPlan.path).toBe(
      '/databases/{databaseName}/schemas/{schemaName}/tables/{tableName}/snapshots/{snapshotId}/go-back-plan',
    )
  })

  describe('on the mock API', () => {
    beforeEach(async () => {
      await signInAs(createPinia())
      mockConfig.taskDurationMs = 60
      await enable({ maxPerTable: 3 })
    })

    const snap = async (t: { schema: string; name: string }, label: string): Promise<number> => {
      await finished((await endpoints.createTableSnapshot(db, t.schema, t.name, { label })).id)
      return (await endpoints.listTableSnapshots(db, t.schema, t.name)).items[0]!.id
    }

    it('plans the lock, the kept state and what is lost, and says that a snapshot can be gone back to', async () => {
      const t = await ordinary()
      const id = await snap(t, 'monday')
      const listed = (await endpoints.listTableSnapshots(db, t.schema, t.name)).items[0]!
      expect(listed.canGoBack).toBe(true)
      const plan = await endpoints.getTableSnapshotGoBackPlan(db, t.schema, t.name, id)
      expect(plan.refusals).toEqual([])
      expect(plan.lock).toMatchObject({ scope: 'local', maxHoldSeconds: 600, waitSeconds: 30 })
      expect(plan.keepBefore).toMatchObject({ enabled: true, extraSnapshots: 1 })
      expect(plan.lost.join(' ')).toMatch(/since the snapshot was taken is gone/)
      const bare = await endpoints.getTableSnapshotGoBackPlan(db, t.schema, t.name, id, false)
      expect(bare.keepBefore).toMatchObject({ enabled: false, extraSnapshots: 0 })
      expect(bare.lost.join(' ')).toMatch(/not kept/)
      // a table of every node is locked on every node
      const d = await distributed()
      const did = await snap(d, 'cut')
      expect(
        (await endpoints.getTableSnapshotGoBackPlan(db, d.schema, d.name, did)).lock.scope,
      ).toBe('everywhere')
    })

    it('refuses a going back that is not confirmed, that is acknowledged wrongly or that is over the limit', async () => {
      const t = await ordinary()
      const id = await snap(t, 'monday')
      await expect(
        endpoints.revertTableToSnapshot(db, t.schema, t.name, id, { confirm: t.name }),
      ).rejects.toMatchObject({ code: 'validation_failed' })
      await expect(
        endpoints.revertTableToSnapshot(db, t.schema, t.name, id, {
          confirm: `${t.schema}.${t.name}`,
          acknowledge: ['everything' as never],
        }),
      ).rejects.toMatchObject({ code: 'validation_failed' })
      await snap(t, 'tuesday')
      await snap(t, 'wednesday')
      // three snapshots, the limit is three: the kept state would be a fourth
      await expect(
        endpoints.revertTableToSnapshot(db, t.schema, t.name, id, {
          confirm: `${t.schema}.${t.name}`,
        }),
      ).rejects.toMatchObject({ code: 'snapshot_limit' })
      const task = await endpoints.revertTableToSnapshot(db, t.schema, t.name, id, {
        confirm: `${t.schema}.${t.name}`,
        keepBefore: false,
      })
      expect(task.kind).toBe('table.snapshot.revert')
      expect(task.subject).toEqual({ type: 'table', id: `${db}/${t.schema}.${t.name}` })
      await finished(task.id)
      expect((await endpoints.listTableSnapshots(db, t.schema, t.name)).items).toHaveLength(3)
      await expect(
        endpoints.revertTableToSnapshot(db, 'public', 'orders', id, {
          confirm: 'public.orders',
        }),
      ).rejects.toMatchObject({ code: 'not_found' })
    })

    it('keeps the state before as a snapshot that never expires, and refuses a ledger table', async () => {
      const t = await ordinary()
      const id = await snap(t, 'monday')
      const task = await endpoints.revertTableToSnapshot(db, t.schema, t.name, id, {
        confirm: `${t.schema}.${t.name}`,
      })
      await finished(task.id)
      const items = (await endpoints.listTableSnapshots(db, t.schema, t.name)).items
      expect(items).toHaveLength(2)
      expect(items[0]).toMatchObject({
        label: `before going back to #${id}`,
        state: 'ready',
        expiresAt: null,
        canGoBack: true,
      })
      await endpoints.updateCloneSnapshotSettings({ tableSnapshots: { enabled: false } })
      await expect(
        endpoints.getTableSnapshotGoBackPlan(db, t.schema, t.name, id),
      ).rejects.toMatchObject({ code: 'clone_snapshot_disabled' })
    })
  })

  describe('in the panel of the table page', () => {
    it('shows the plan, keeps the button off until the name of the table is typed, and starts the going back', async () => {
      mockConfig.taskDurationMs = 60
      const user = userEvent.setup()
      const t = await ordinary()
      await renderApp(`/databases/${db}/tables/${t.schema}/${t.name}`)
      await enable()
      await finished((await endpoints.createTableSnapshot(db, t.schema, t.name, { label: 'w' })).id)
      await user.click(await screen.findByTestId('tsnap-goback-1', {}, { timeout: 30_000 }))
      expect(await screen.findByTestId('tsnap-goback-warning')).toHaveTextContent(/is gone/)
      expect(await screen.findByTestId('tsnap-goback-lock')).toHaveTextContent(/on this node/)
      expect(await screen.findByTestId('tsnap-goback-lost')).toHaveTextContent(/kept as a snapshot/)
      const start = screen.getByTestId('tsnap-goback-start')
      expect(start).toHaveAttribute('aria-disabled', 'true')
      await user.type(screen.getByTestId('tsnap-goback-confirm'), `${t.schema}.${t.name}`)
      await waitFor(() => expect(start).not.toHaveAttribute('aria-disabled', 'true'))
      // switching the kept state off asks for the plan again, and says that nothing is kept
      await user.click(screen.getByTestId('tsnap-goback-keep'))
      expect(await screen.findByTestId('tsnap-goback-lost')).toHaveTextContent(/not kept/)
      await user.click(screen.getByTestId('tsnap-goback-keep'))
      expect(await screen.findByText(/kept as a snapshot of this table/)).toBeInTheDocument()
      await waitFor(() =>
        expect(screen.getByTestId('tsnap-goback-start')).not.toHaveAttribute(
          'aria-disabled',
          'true',
        ),
      )
      await user.click(screen.getByTestId('tsnap-goback-start'))
      expect(await screen.findByTestId('tsnap-goback-started')).toHaveTextContent(/goes back/i)
      expect(await screen.findByTestId('tsnap-2', {}, { timeout: 30_000 })).toHaveTextContent(
        'before going back to #1',
      )
    })

    it('does not keep the notice of one going back when another snapshot is chosen', async () => {
      mockConfig.taskDurationMs = 60
      const user = userEvent.setup()
      const t = await ordinary()
      await renderApp(`/databases/${db}/tables/${t.schema}/${t.name}`)
      await enable({ maxPerTable: 5 })
      await finished((await endpoints.createTableSnapshot(db, t.schema, t.name, { label: 'a' })).id)
      await finished((await endpoints.createTableSnapshot(db, t.schema, t.name, { label: 'b' })).id)
      await user.click(await screen.findByTestId('tsnap-goback-1', {}, { timeout: 30_000 }))
      expect(await screen.findByTestId('tsnap-goback-lost')).toBeInTheDocument()
      await user.type(screen.getByTestId('tsnap-goback-confirm'), `${t.schema}.${t.name}`)
      const start = screen.getByTestId('tsnap-goback-start')
      await waitFor(() => expect(start).not.toHaveAttribute('aria-disabled', 'true'))
      await user.click(start)
      expect(await screen.findByTestId('tsnap-goback-started')).toBeInTheDocument()
      await user.click(await screen.findByTestId('tsnap-goback-2', {}, { timeout: 30_000 }))
      await waitFor(() => expect(screen.queryByTestId('tsnap-goback-started')).toBeNull())
    })
  })
})

describe('user-partitioned and columnar tables (design 14.1, step 14)', () => {
  beforeEach(async () => {
    await signInAs(createPinia())
    mockConfig.taskDurationMs = 60
    seedTimeseries(getState())
    seedPartitioned(getState())
    await enable()
  })

  it('plans an ordinary partitioned table as one plain copy of every partition, and refuses a distributed one', async () => {
    const plan = await endpoints.getTableSnapshotPlan(db, 'public', 'metrics')
    expect(plan).toMatchObject({ tableClass: 'ordinary', layout: 'partitioned', refusals: [] })
    const task = await endpoints.createTableSnapshot(db, 'public', 'metrics', { label: 'p' })
    await finished(task.id)
    const s = (await endpoints.listTableSnapshots(db, 'public', 'metrics')).items[0]!
    expect(s.canGoBack).toBe(true)
    const back = await endpoints.getTableSnapshotGoBackPlan(db, 'public', 'metrics', s.id)
    expect(back.refusals).toEqual([])
    // a distributed table that is partitioned by the user waits for the cluster test
    const refused = await endpoints.getTableSnapshotPlan(db, 'public', 'measurements')
    expect(refused.tableClass).toBe('other')
    expect(refused.refusals[0]).toMatchObject({ code: 'table_not_supported' })
  })

  it('says what the copy is for a heap table', async () => {
    const t = await ordinary()
    expect((await endpoints.getTableSnapshotPlan(db, t.schema, t.name)).layout).toBe('heap')
  })
})
