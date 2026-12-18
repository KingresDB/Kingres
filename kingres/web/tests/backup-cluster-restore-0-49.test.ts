// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The restore of a cluster in the console (contract 0.49.0, phase 22, design 13.2 and 21): the plan with what it costs, the typed confirmation (the word, the name of the
// cluster, the name of the restore point) and the five acknowledgements, and the live transfer that the restore has to end.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { createTask } from '@/mocks/state'
import { backupMockState } from '@/mocks/backup'
import { applySwitches } from '@/mocks/switches'
import { renderApp } from './helpers'

const sw = (q: string) => applySwitches(new URLSearchParams(q), getState())
const dialogOf = async (name: RegExp) => within(await screen.findByRole('dialog', { name }))

beforeEach(() => {
  sw('backup=on')
})

async function planTheCluster(user: ReturnType<typeof userEvent.setup>) {
  await renderApp('/backup?tab=restore')
  await user.selectOptions(await screen.findByTestId('restore-kind'), 'cluster')
  // the fields of a table, a database and an instance are not there, and neither is a choice of time
  for (const id of ['restore-database', 'restore-new-name', 'restore-group', 'restore-target'])
    expect(screen.queryByTestId(id)).not.toBeInTheDocument()
  expect(screen.getByTestId('restore-cluster-words')).toHaveTextContent(/earlier moment/i)
  await user.click(screen.getByTestId('restore-plan'))
  return within(await screen.findByTestId('restore-plan-view'))
}

describe('the restore of a cluster', () => {
  it('the plan says what it costs, and the dialog needs the typed words and every acknowledgement before it starts', async () => {
    const user = userEvent.setup()
    const view = await planTheCluster(user)
    expect(view.getByTestId('restore-cluster-total')).toHaveTextContent(/about 7 minutes/i)
    expect(view.getByTestId('restore-cluster-ledger')).toHaveTextContent(/1200 blocks published/i)
    expect(view.getByTestId('restore-cluster-sequences')).toBeInTheDocument()
    const point = backupMockState().points[0]!
    await user.click(view.getByTestId('restore-start'))
    const dlg = await dialogOf(/restore the cluster/i)
    const go = dlg.getByRole('button', { name: /start the restore/i })
    expect(go).toBeDisabled()
    await user.type(dlg.getByLabelText(/^type/i), 'restore')
    await user.type(dlg.getByTestId('restore-type-cluster'), 'prod-us')
    await user.type(dlg.getByTestId('restore-type-point'), point.name)
    for (const box of within(dlg.getByTestId('restore-cluster-acks')).getAllByRole('checkbox'))
      await user.click(box)
    // the name of another cluster is not the name of this one
    expect(go).toBeDisabled()
    await user.clear(dlg.getByTestId('restore-type-cluster'))
    await user.type(dlg.getByTestId('restore-type-cluster'), 'prod-eu')
    await waitFor(() => expect(go).toBeEnabled())
    // one acknowledgement taken back stops it again
    const boxes = within(dlg.getByTestId('restore-cluster-acks')).getAllByRole('checkbox')
    await user.click(boxes[3]!)
    expect(go).toBeDisabled()
    await user.click(boxes[3]!)
    await waitFor(() => expect(go).toBeEnabled())
    await user.click(go)
    expect(await dlg.findByText(/finished/i, undefined, { timeout: 30_000 })).toBeInTheDocument()
    const r = backupMockState().restores[0]!
    expect(r.kind).toBe('cluster')
    expect(r.state).toBe('completed')
  })

  it('a live transfer is named, ends only when the person says so, and the other refusals still stop the button', async () => {
    const user = userEvent.setup()
    backupMockState().planRefusals = [{ code: 'transfer_active', text: 'a transfer is active' }]
    const view = await planTheCluster(user)
    expect(view.getByTestId('restore-transfer')).toHaveTextContent(/live transfer is active/i)
    expect(view.getByTestId('restore-start')).not.toHaveAttribute('aria-disabled', 'true')
    await user.click(view.getByTestId('restore-start'))
    const dlg = await dialogOf(/restore the cluster/i)
    const go = dlg.getByRole('button', { name: /start the restore/i })
    await user.type(dlg.getByLabelText(/^type/i), 'restore')
    await user.type(dlg.getByTestId('restore-type-cluster'), 'prod-eu')
    await user.type(dlg.getByTestId('restore-type-point'), backupMockState().points[0]!.name)
    for (const box of within(dlg.getByTestId('restore-cluster-acks')).getAllByRole('checkbox'))
      await user.click(box)
    expect(go).toBeDisabled() // the transfer is not ended yet
    await user.click(dlg.getByTestId('restore-end-transfers'))
    await waitFor(() => expect(go).toBeEnabled())
  })

  it('a restore of a cluster that is paused can be resumed or rolled back, and a finished one cleaned up, as the restore of an instance can', async () => {
    const user = userEvent.setup()
    // the restore stays `running`; it is its task that is paused (resume and rollback are for that one only)
    const paused = createTask(getState(), {
      kind: 'backup.restore.cluster',
      subject: { type: 'cluster', id: 'backup-restore' },
      steps: ['Promote the groups'],
      apply: () => {},
    })
    getState().tasks.find((x) => x.task.id === paused.id)!.task.state = 'paused'
    const base = {
      taskId: null as number | null,
      target: {},
      plan: {},
      startedAt: null,
      finishedAt: null,
      report: null,
      createdAt: '2026-12-01T10:00:00Z',
      requestedBy: 'admin',
    }
    backupMockState().restores.unshift(
      { ...base, id: 71, taskId: paused.id, kind: 'cluster', state: 'running' },
      { ...base, id: 72, kind: 'cluster', state: 'completed' },
      { ...base, id: 73, kind: 'table', state: 'completed' },
    )
    await renderApp('/backup?tab=restore')
    expect(await screen.findByTestId('restore-resume-71')).toBeInTheDocument()
    expect(screen.getByTestId('restore-rollback-71')).toBeInTheDocument()
    expect(screen.getByTestId('restore-cleanup-72')).toBeInTheDocument()
    // a restore of a table leaves nothing to end
    expect(screen.queryByTestId('restore-cleanup-73')).not.toBeInTheDocument()
    await user.click(screen.getByTestId('restore-rollback-71'))
    const end = await dialogOf(/roll the restore back/i)
    await user.click(end.getByRole('button', { name: /roll the restore back/i }))
    expect(await end.findByText(/finished/i, undefined, { timeout: 30_000 })).toBeInTheDocument()
    expect(backupMockState().restores.find((x) => x.id === 71)!.state).toBe('rolledBack')
  })

  it('a refusal that is not a transfer blocks the button with its words', async () => {
    const user = userEvent.setup()
    backupMockState().planRefusals = [{ code: 'scratch_no_room', text: 'server a has no room' }]
    const view = await planTheCluster(user)
    await waitFor(() =>
      expect(view.getByTestId('restore-start')).toHaveAttribute('aria-disabled', 'true'),
    )
    expect(view.getAllByText(/server a has no room/i).length).toBeGreaterThan(0)
  })
})
