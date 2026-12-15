// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// On a narrow screen the member table of a shard group became a sideways scroll in which the State column was cut
// ("Runni"). It is a table-cards table now: below 640 px each row is a card, every value under its column name.
import { describe, expect, it } from 'vitest'
import { screen } from '@testing-library/vue'
import { renderApp } from './helpers'

describe('the member tables of the Replication page', () => {
  it('are table-cards tables whose cells carry their column names', async () => {
    await renderApp('/replication')
    const tables = await screen.findAllByRole('table')
    const members = tables.filter((t) =>
      t.querySelector('caption')?.textContent?.includes('Members of'),
    )
    expect(members.length).toBeGreaterThan(0)
    for (const t of members) {
      expect(t.classList.contains('table-cards')).toBe(true)
      const row = t.querySelector('tbody tr') as HTMLElement
      const labels = Array.from(row.querySelectorAll('td[data-label]')).map((c) =>
        c.getAttribute('data-label'),
      )
      expect(labels).toEqual(['Server', 'Role', 'State', 'Sync state', 'Lag', 'Timeline'])
    }
  })
})
