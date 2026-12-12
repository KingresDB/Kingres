// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.4.1, C24: the Overview tab of the Ledger page names its panel with aria-controls; the panel must exist
// also when no database uses the ledger (axe: aria-valid-attr-value, critical).
import { describe, expect, it } from 'vitest'
import { screen } from '@testing-library/vue'
import { getState } from '@/mocks/http'
import { renderApp } from './helpers'

describe('the Ledger page without a database that uses the ledger', () => {
  it('keeps the tab panel the selected tab controls', async () => {
    for (const d of getState().databases)
      d.info.ledger = { mode: 'off', digestIntervalSeconds: 3600 }
    await renderApp('/ledger')
    await screen.findByText(/no database uses the ledger/i)
    const tab = screen.getByRole('tab', { name: 'Overview' })
    const panel = document.getElementById(tab.getAttribute('aria-controls') ?? '')
    expect(panel).not.toBeNull()
    expect(panel?.getAttribute('role')).toBe('tabpanel')
    expect(panel?.getAttribute('aria-labelledby')).toBe(tab.id)
  })
})
