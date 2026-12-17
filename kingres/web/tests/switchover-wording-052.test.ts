// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.5.2: a planned switchover is called a switchover in the banner and the title, and a shard group has one name in the failover texts.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { nextTick } from 'vue'
import { screen, within } from '@testing-library/vue'
import type { FailoverStatus } from '@/api/types'
import { endpoints } from '@/api/endpoints'
import { keys } from '@/api/queries'
import {
  failoverBanner,
  groupTitle,
  isSwitchover,
  resetSwitchoverLatch,
  runName,
} from '@/lib/failover'
import { renderApp } from './helpers'

const run = (over: Partial<FailoverStatus> = {}): FailoverStatus => ({
  state: 'running',
  phase: 'quiescing',
  kind: 'failover',
  trigger: 'manual',
  taskId: 7,
  serverId: '10.0.0.12',
  startedAt: '2026-11-19T10:00:00Z',
  pausedReason: null,
  needsDecision: [],
  groups: [
    { shardGroupId: 1, state: 'frozen', fromServerId: '10.0.0.12', toServerId: '10.0.0.13' },
  ],
  cancellable: true,
  lastReport: null,
  ...over,
})

describe('switchover wording', () => {
  beforeEach(() => resetSwitchoverLatch())
  it('calls a run in a switchover phase a switchover, in the banner and the name', () => {
    expect(failoverBanner(run())?.heading).toBe(
      'Switchover of server 10.0.0.12 is running: group 1 of 1.',
    )
    expect(runName(run({ phase: 'verifying' }))).toBe('Switchover of server 10.0.0.12')
    expect(
      isSwitchover(
        run({
          phase: 'checking',
          groups: [{ shardGroupId: 1, state: 'frozen', fromServerId: 'a', phase: 'stopping' }],
        }),
      ),
    ).toBe(true)
  })
  it('keeps failover for the other runs', () => {
    expect(runName(run({ phase: 'promoting' }))).toBe('Failover of server 10.0.0.12')
    expect(isSwitchover(run({ trigger: 'automatic' }))).toBe(false)
    expect(isSwitchover(run({ kind: 'restorePreferredPrimaries' }))).toBe(false)
  })
  it('names a shard group as the rest of the console does', () => {
    expect(groupTitle(1, false)).toBe('Shard group 1')
    expect(groupTitle(0, true)).toBe('Map group (group 0)')
  })
})

// Review of 0.5.2: the name of a run must not change while it runs. A run seen in a switchover phase stays a switchover for
// the rest of its task (the phases after the verification and the end included); a hard failover is never one.
describe('the name of a run is latched per task', () => {
  beforeEach(() => resetSwitchoverLatch())
  const name = (over: Partial<FailoverStatus>) => runName(run(over))

  it('early phases before the quiesce are named a failover, the quiesce makes it a switchover, and it stays one to the end', () => {
    expect(name({ phase: 'checking', groups: [] })).toBe('Failover of server 10.0.0.12')
    expect(name({ phase: 'choosing', groups: [] })).toBe('Failover of server 10.0.0.12')
    for (const phase of ['quiescing', 'waitingForTransactions', 'stopping', 'verifying']) {
      expect(name({ phase })).toBe('Switchover of server 10.0.0.12')
    }
    for (const phase of [
      'waitingForLease',
      'promoting',
      'followingCatalog',
      'repointing',
      'finishing',
    ]) {
      expect(name({ phase, groups: [] })).toBe('Switchover of server 10.0.0.12')
    }
    // The ended status (idle, nothing in it but the task) is still the same switchover.
    expect(isSwitchover(run({ state: 'idle', phase: null, groups: [] }))).toBe(true)
    expect(failoverBanner(run({ phase: 'promoting', groups: [] }))?.heading).toMatch(
      /^Switchover of server/,
    )
  })
  it('is latched by the task id: another task starts again as a failover', () => {
    expect(isSwitchover(run({ phase: 'verifying' }))).toBe(true)
    expect(isSwitchover(run({ taskId: 8, phase: 'promoting', groups: [] }))).toBe(false)
    expect(isSwitchover(run({ taskId: 7, phase: 'promoting', groups: [] }))).toBe(true)
  })
  it('a run that ends without having been seen in a switchover phase keeps the failover name', () => {
    expect(name({ phase: 'checking', groups: [] })).toBe('Failover of server 10.0.0.12')
    expect(name({ phase: 'promoting', groups: [] })).toBe('Failover of server 10.0.0.12')
    expect(isSwitchover(run({ state: 'idle', phase: null, groups: [] }))).toBe(false)
  })
  it('a hard failover is never named a switchover, and neither are an automatic run and a restore', () => {
    for (const phase of [
      'checking',
      'waitingForLease',
      'choosing',
      'promoting',
      'followingCatalog',
      'finishing',
    ]) {
      expect(name({ taskId: 9, phase, groups: [] })).toBe('Failover of server 10.0.0.12')
    }
    expect(isSwitchover(run({ taskId: 9, state: 'idle', phase: null, groups: [] }))).toBe(false)
    expect(isSwitchover(run({ taskId: 10, trigger: 'automatic', phase: 'verifying' }))).toBe(false)
    expect(
      isSwitchover(run({ taskId: 11, kind: 'restorePreferredPrimaries', phase: 'verifying' })),
    ).toBe(false)
    expect(
      isSwitchover(run({ taskId: 10, trigger: 'automatic', phase: 'promoting', groups: [] })),
    ).toBe(false)
  })
})

describe('the failover card keeps the name while the run goes on', () => {
  afterEach(() => vi.restoreAllMocks())
  it('says Switchover in the title, the cancel button and the end announcement after the verification', async () => {
    resetSwitchoverLatch()
    let current: FailoverStatus = run({ phase: 'checking', groups: [] })
    vi.spyOn(endpoints, 'getFailoverStatus').mockImplementation(async () => current)
    const app = await renderApp('/replication')
    const set = async (next: FailoverStatus) => {
      current = next
      app.queryClient.setQueryData(keys.failover, next)
      await nextTick()
    }
    const card = await screen.findByTestId('failover-progress')
    // Before the quiesce: a failover is an acceptable name.
    expect(within(card).getByRole('heading', { name: /^failover of server/i })).toBeInTheDocument()
    await set(run({ phase: 'quiescing' }))
    expect(
      await within(card).findByRole('heading', { name: /^switchover of server/i }),
    ).toBeInTheDocument()
    await set(run({ phase: 'verifying' }))
    await set(run({ phase: 'promoting', groups: [] }))
    expect(
      within(card).getByRole('heading', { name: /^switchover of server/i }),
    ).toBeInTheDocument()
    expect(within(card).getByTestId('cancel-failover')).toHaveTextContent(/cancel the switchover/i)
    await set(run({ state: 'idle', phase: null, serverId: null, groups: [] }))
    expect(
      await screen.findByText(
        /^Switchover of server 10\.0\.0\.12 has ended\.$/,
        {},
        { timeout: 3000 },
      ),
    ).toBeInTheDocument()
  })
  it('a hard failover is never a switchover in the card', async () => {
    resetSwitchoverLatch()
    let current: FailoverStatus = run({ taskId: 21, phase: 'checking', groups: [] })
    vi.spyOn(endpoints, 'getFailoverStatus').mockImplementation(async () => current)
    const app = await renderApp('/replication')
    const card = await screen.findByTestId('failover-progress')
    for (const phase of [
      'waitingForLease',
      'choosing',
      'promoting',
      'followingCatalog',
      'finishing',
    ]) {
      current = run({ taskId: 21, phase, groups: [] })
      app.queryClient.setQueryData(keys.failover, current)
      await nextTick()
      expect(
        within(card).getByRole('heading', { name: /^failover of server/i }),
      ).toBeInTheDocument()
    }
    expect(within(card).getByTestId('cancel-failover')).toHaveTextContent(/cancel the failover/i)
  })
})
