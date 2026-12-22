// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Issue 117 (ADR 0088): the readiness of a configuration change. The History tab opens a panel that says, per server, whether the
// change is effective, and what the answer covers; a server that is waiting or did not answer is never shown as ready; a change that a
// later one superseded says so.
import { describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { takeConfigServerDown } from '@/mocks/config'
import { getState } from '@/mocks/http'
import { endpoints } from '@/api/endpoints'
import { renderApp } from './helpers'

describe('the readiness of a change (issue 117)', () => {
  it('opens from the history and shows every server of a settled change as effective', async () => {
    const user = userEvent.setup()
    await renderApp('/configuration?tab=changes')
    await user.click(await screen.findByRole('button', { name: 'Readiness of change 6' }))
    const dialog = within(await screen.findByRole('dialog', { name: 'Readiness of change 6' }))
    expect(await dialog.findByTestId('readiness-result')).toHaveTextContent(/Ready on every server/)
    expect(dialog.getAllByText('Effective').length).toBeGreaterThan(0)
    const cov = dialog.getByTestId('readiness-coverage')
    expect(cov).toHaveTextContent('Connections made now.')
    expect(cov).toHaveTextContent(/Not read: role level settings/)
    await user.click(dialog.getByRole('button', { name: 'Close' }))
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })

  it('says a change is superseded and names the later one', async () => {
    const user = userEvent.setup()
    await renderApp('/configuration?tab=changes')
    // Change 2 was followed by a later change of the same value (see the history of the mock).
    await user.click(await screen.findByRole('button', { name: 'Readiness of change 2' }))
    const d = within(await screen.findByRole('dialog', { name: 'Readiness of change 2' }))
    expect(await d.findByTestId('readiness-result')).toHaveTextContent(/Superseded/)
    expect(d.getByTestId('superseded')).toHaveTextContent(/superseded by change \d+/)
  })

  it('never shows a server that did not answer as ready', async () => {
    const user = userEvent.setup()
    await renderApp('/configuration?tab=changes')
    await screen.findByTestId('change-6')
    takeConfigServerDown(getState(), '10.0.0.11')
    await user.click(await screen.findByRole('button', { name: 'Readiness of change 6' }))
    const d = within(await screen.findByRole('dialog', { name: 'Readiness of change 6' }))
    await waitFor(() =>
      expect(d.getByTestId('readiness-result')).toHaveTextContent(/did not answer/),
    )
    expect(
      within(d.getAllByTestId('readiness-10.0.0.11')[0]!).getByText('Did not answer'),
    ).toBeInTheDocument()
    expect(d.getAllByText('did not answer').length).toBeGreaterThan(0)
  })
})

describe('the mock answers like the server', () => {
  it('needs exactly one selector and answers 404 for an unknown change', async () => {
    await renderApp('/configuration')
    await expect(endpoints.getConfigReadiness({})).rejects.toMatchObject({ status: 400 })
    await expect(endpoints.getConfigReadiness({ changeId: 1, revision: 1 })).rejects.toMatchObject({
      status: 400,
    })
    await expect(endpoints.getConfigReadiness({ changeId: 99999 })).rejects.toMatchObject({
      status: 404,
    })
    const r = await endpoints.getConfigReadiness({ changeId: 6 })
    expect(r.coverage.freshConnections).toBe('assessed')
    expect(r.changes.every((c) => c.sessionEffect !== undefined)).toBe(true)
  })
})
