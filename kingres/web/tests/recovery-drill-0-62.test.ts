// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Issue 118 (ADR 0089): the recovery report of a failover keeps the service, the redundancy and what clients saw apart, and never invents a
// time; the drill report of a restore says "untested" or "completed, data not verified" until something is recorded about its data.
import { describe, expect, it } from 'vitest'
import { endpoints } from '@/api/endpoints'
import { getState } from '@/mocks/http'
import { screen, within } from '@testing-library/vue'
import FailoverRecoveryPanel from '@/components/FailoverRecoveryPanel.vue'
import type { FailoverReport } from '@/api/types'
import { renderApp, renderComponent } from './helpers'

function seedReport(id: number): FailoverReport {
  const started = Date.now() - 120_000
  const report = {
    id,
    kind: 'failover',
    trigger: 'manual',
    serverId: 'a',
    outcome: 'completed',
    startedAt: new Date(started).toISOString(),
    finishedAt: new Date(started + 45_000).toISOString(),
    requestedBy: 'admin',
    totals: {
      groupsTotal: 1,
      groupsDone: 1,
      groupsFailed: 0,
      groupsSkipped: 0,
      durationSeconds: 45,
    },
    dataLossPossible: false,
    error: null,
    mode: 'hard',
    options: { mode: 'hard' },
    groups: [{ shardGroupId: 1, fromServerId: 'a', toServerId: 'b', outcome: 'done' }],
    events: [],
  } as unknown as FailoverReport
  getState().failover.reports.unshift(report)
  return report
}

describe('the recovery reports (issue 118)', () => {
  it('leaves every time that nobody recorded unknown and shows a client observation as external', async () => {
    await renderApp('/')
    const report = seedReport(88)
    const before = await endpoints.getFailoverRecoveryReport(report!.id)
    const g = before.groups[0]!
    expect(g.redundancy.known).toBe(false)
    expect(g.durations.toFirstClientRead).toBeNull()
    expect(g.milestones.find((m) => m.kind === 'redundancyRestored')?.source).toBe('unknown')

    await endpoints.recordRecoveryObservation({
      subjectType: 'failoverReport',
      subjectId: String(report!.id),
      kind: 'clientRead',
      shardGroupId: 1,
      result: 'pass',
      observedAt: new Date(Date.parse(report!.startedAt) + 20_000).toISOString(),
      detail: 'first read through the entry node',
    })
    const after = await endpoints.getFailoverRecoveryReport(report!.id)
    const read = after.groups[0]!.milestones.find((m) => m.kind === 'firstClientRead')!
    expect(read.source).toBe('external')
    expect(after.groups[0]!.durations.toFirstClientRead).toBe(20)
    expect(after.notClaimed.length).toBeGreaterThan(0)
  })

  it('shows the recovery in the failover report without a guess', async () => {
    await renderApp('/')
    seedReport(89)
    await renderComponent(FailoverRecoveryPanel, { reportId: 89 })
    const panel = within(await screen.findByTestId('recovery-panel'))
    const group = within(await panel.findByTestId('recovery-group-1'))
    const unread = group.getByTestId('recovery-firstClientRead')
    expect(unread).toHaveTextContent('not recorded')
    expect(unread.textContent!.match(/not recorded/g)).toHaveLength(1)
    expect(group.getByTestId('recovery-promoted')).toHaveTextContent('recorded by KingresDB')
    expect(group.getByTestId('recovery-redundancy')).toHaveTextContent(/unknown, not instant/)
    expect(panel.getByTestId('recovery-not-claimed')).toHaveTextContent(/first failed request/)
  })

  it('refuses an observation that is not valid', async () => {
    await renderApp('/')
    await expect(
      endpoints.recordRecoveryObservation({
        subjectType: 'restore',
        subjectId: '1',
        kind: 'dataCheck',
        observedAt: new Date().toISOString(),
      }),
    ).rejects.toMatchObject({ status: 400 })
  })
  it('refuses what cannot mean anything (422)', async () => {
    await renderApp('/')
    seedReport(90)
    const base = {
      subjectType: 'failoverReport' as const,
      subjectId: '90',
      observedAt: new Date().toISOString(),
    }
    await expect(
      endpoints.recordRecoveryObservation({ ...base, kind: 'clientRead', shardGroupId: 1 }),
    ).rejects.toMatchObject({ status: 422 })
    await expect(
      endpoints.recordRecoveryObservation({
        ...base,
        subjectId: '090',
        kind: 'clientRead',
        shardGroupId: 1,
        result: 'pass',
      }),
    ).rejects.toMatchObject({ status: 422 })
    await expect(
      endpoints.recordRecoveryObservation({ ...base, kind: 'clientWrite', result: 'pass' }),
    ).rejects.toMatchObject({ status: 422 })
  })
})
