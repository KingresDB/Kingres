// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.4.1, C08 and C25: "Watched only: the group has no standby" must not be said for a group that lists a standby, and
// the lease sentence has no stray space before the semicolon.
import { describe, expect, it } from 'vitest'
import { screen } from '@testing-library/vue'
import GroupLeaseInfo from '@/components/GroupLeaseInfo.vue'
import { renderComponent } from './helpers'

const lease = (over: Record<string, unknown> = {}) => ({
  holder: '10.0.0.11',
  state: 'held',
  enforced: false,
  remainingMillis: 5300,
  ...over,
})

describe('the lease of a group', () => {
  it('does not say that the group has no standby when it lists one', async () => {
    await renderComponent(GroupLeaseInfo, { lease: lease(), standbyCount: 1 })
    const text = screen.getByTestId('lease-enforcement').textContent ?? ''
    expect(text).toMatch(/Watched only/)
    expect(text).toMatch(/lists a standby/)
    expect(text).not.toMatch(/has no standby/)
  })

  it('still says it for a group without a standby', async () => {
    await renderComponent(GroupLeaseInfo, { lease: lease(), standbyCount: 0 })
    expect(screen.getByTestId('lease-enforcement')).toHaveTextContent(/group has no standby/)
  })

  it('a lost lease with a standby listed does not claim there is none', async () => {
    await renderComponent(GroupLeaseInfo, { lease: lease({ state: 'lost' }), standbyCount: 2 })
    expect(screen.getByTestId('lease-text')).not.toHaveTextContent(/has no standby/)
  })

  it('has no space before the semicolon after the lease', async () => {
    await renderComponent(GroupLeaseInfo, { lease: lease({ enforced: true }), standbyCount: 1 })
    const text = (screen.getByTestId('lease-text').textContent ?? '').replace(/\s+/g, ' ')
    expect(text).toMatch(/holds the lease; 5\.3 s left/)
  })
})
