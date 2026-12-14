// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Issue 81: whether a group's lease is enforced is the answer of the server that runs its primary (contract 0.56.0
// `enforcedBy`), so the text must be the same on every server and name that server; it says "not known" when that
// server could not be asked, and keeps the old text for a server that does not send `enforcedBy`.
import { describe, expect, it } from 'vitest'
import { screen } from '@testing-library/vue'
import GroupLeaseInfo from '@/components/GroupLeaseInfo.vue'
import { leaseView } from '@/mocks/state'
import { renderComponent } from './helpers'

const lease = (over: Record<string, unknown> = {}) => ({
  holder: 'kc3-n2',
  state: 'granted',
  enforced: true,
  enforcedBy: 'kc3-n2',
  remainingMillis: 5300,
  ...over,
})

describe('the enforcement of a lease, said the same on every server', () => {
  it('a group enforced by another server says Enforced and names that server', async () => {
    await renderComponent(GroupLeaseInfo, { lease: lease(), standbyCount: 1 })
    expect(screen.getByTestId('lease-enforced')).toHaveTextContent(/^\s*⚑\s*Enforced\s*$/)
    const text = (screen.getByTestId('lease-enforcement').textContent ?? '').replace(/\s+/g, ' ')
    expect(text).toMatch(/Enforced by server kc3-n2 : the group has a standby/)
    expect(text).not.toMatch(/Watched only/)
  })

  it('a group the server that runs the primary does not enforce says Watched only and names it', async () => {
    await renderComponent(GroupLeaseInfo, { lease: lease({ enforced: false }), standbyCount: 0 })
    expect(screen.getByTestId('lease-enforced')).toHaveTextContent(/Watched only/)
    const text = (screen.getByTestId('lease-enforcement').textContent ?? '').replace(/\s+/g, ' ')
    expect(text).toMatch(/Watched only \(decided by server kc3-n2\): the group has no standby/)
  })

  it('says that it is not known when the primary server could not be asked', async () => {
    await renderComponent(GroupLeaseInfo, {
      lease: lease({ enforced: false, enforcedBy: null }),
      standbyCount: 1,
    })
    expect(screen.getByTestId('lease-enforced')).toHaveTextContent(/Enforcement not known/)
    const text = screen.getByTestId('lease-enforcement').textContent ?? ''
    expect(text).toMatch(/Not known/)
    expect(text).not.toMatch(/Watched only/)
    expect(text).not.toMatch(/nothing is stopped/)
  })

  it('keeps the old text for a server that sends no enforcedBy', async () => {
    const l = lease({ enforced: false })
    delete (l as Record<string, unknown>).enforcedBy
    await renderComponent(GroupLeaseInfo, { lease: l, standbyCount: 0 })
    expect(screen.getByTestId('lease-enforced')).toHaveTextContent(/Watched only/)
    expect(screen.getByTestId('lease-enforcement')).toHaveTextContent(/group has no standby/)
  })

  it('the mock names the server that runs the primary', () => {
    const base = { servers: [{ id: 'kc3-n2', silentSince: null }] } as never
    const g = {
      primaryServerId: 'kc3-n2',
      preferredPrimaryServerId: 'kc3-n2',
      standbyServerIds: ['kc3-n3'],
    } as never
    const l = leaseView(base, g)
    expect(l?.enforcedBy).toBe('kc3-n2')
  })
})
