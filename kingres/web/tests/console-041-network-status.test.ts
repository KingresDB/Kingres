// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.4.1, C19: Network access names "Applied revision per server" once, and a server that the status does not mention gets a
// row that says so instead of being left out.
import { describe, expect, it } from 'vitest'
import { screen, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { renderApp } from './helpers'

describe('the applied revision per server', () => {
  it('has one heading, and a row for a server the status does not name', async () => {
    const user = userEvent.setup()
    const state = getState()
    const left = state.servers[state.servers.length - 1]!
    state.network.applyStatus = state.network.applyStatus.filter((s) => s.serverId !== left.id)
    await renderApp('/security')
    await user.click(await screen.findByRole('tab', { name: 'Network access' }))
    await screen.findByRole('heading', { name: 'Applied revision per server' })
    const body = document.body.textContent ?? ''
    expect(body.match(/Applied revision per server/g)).toHaveLength(1)
    const table = screen.getByRole('table', { name: 'Applied revision per server' })
    const flag = within(table).getByTestId('apply-not-reported')
    expect(flag).toHaveTextContent('Not reported')
    expect(flag.closest('tr')).toHaveTextContent(left.id)
  })
})
