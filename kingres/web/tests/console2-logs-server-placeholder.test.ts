// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// A server id is what the Servers page shows (a host name on most clusters), so the filter does not suggest an IP address.
import { describe, expect, it } from 'vitest'
import { screen } from '@testing-library/vue'
import { renderApp } from './helpers'

describe('the server filter of the Logs page', () => {
  it('does not show an example IP address as the placeholder', async () => {
    await renderApp('/logs')
    const input = await screen.findByLabelText(/server id/i)
    expect(input.getAttribute('placeholder')).not.toMatch(/^\d+\.\d+\.\d+\.\d+$/)
  })
})
