// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.5.2: a planned switchover is called a switchover in the banner and the title, and a shard group has one name in the failover texts.
import { describe, expect, it } from 'vitest'
import type { FailoverStatus } from '@/api/types'
import { failoverBanner, groupTitle, isSwitchover, runName } from '@/lib/failover'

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
