// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The Warm-up page (contract 0.40.0, a placeholder number, phase 20) against the mock: off means nothing is asked beyond the overview, the
// switches work, the automatic prewarm shows the load and the stop needs a reason and the check box, a warm table is previewed before it is saved.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { warmupOf } from '@/mocks/warmup'
import { getState } from '@/mocks/http'
import { renderApp } from './helpers'

beforeEach(() => {
  // The mock state is rebuilt for each test by the setup file.
})

async function switchOn(parts: string[]): Promise<void> {
  const w = warmupOf(getState())
  w.settings.enabled = true
  for (const p of parts)
    (w.settings as unknown as Record<string, { enabled: boolean }>)[p]!.enabled = true
}

describe('the Warm-up page', () => {
  it('says that it is off and asks for nothing else while the master switch is off', async () => {
    await renderApp('/warmup')
    expect(await screen.findByTestId('warmup-off', {}, { timeout: 30_000 })).toBeInTheDocument()
    await userEvent.setup().click(screen.getByRole('tab', { name: 'Tables' }))
    expect(await screen.findByTestId('tables-off')).toBeInTheDocument()
    await userEvent.setup().click(screen.getByRole('tab', { name: 'Automatic prewarm' }))
    expect(await screen.findByTestId('autoprewarm-off')).toBeInTheDocument()
    expect(getState().warmup?.settings.enabled).toBe(false)
  })

  it('switches Warm-up on after a confirmation that says what it does, then a part on', async () => {
    const user = userEvent.setup()
    await renderApp('/warmup')
    await user.click(await screen.findByTestId('warmup-master', {}, { timeout: 30_000 }))
    const d = within(await screen.findByRole('dialog', { name: /Switch Warm-up on/ }))
    expect(d.getByText(/stores the switch and nothing else/)).toBeInTheDocument()
    await user.click(d.getByRole('button', { name: 'Switch on' }))
    await waitFor(() => expect(getState().warmup?.settings.enabled).toBe(true))
    await user.click(await screen.findByTestId('warmup-part-autoPrewarm'))
    await waitFor(() => expect(getState().warmup?.settings.autoPrewarm.enabled).toBe(true))
  })

  it('shows the load of the automatic prewarm and stops it with a reason and the check box', async () => {
    const user = userEvent.setup()
    await renderApp('/warmup?tab=autoprewarm')
    await switchOn(['autoPrewarm'])
    expect(
      await screen.findByTestId('autoprewarm-table', {}, { timeout: 30_000 }),
    ).toHaveTextContent(/1: loading \(shop\)/)
    await user.click(screen.getByTestId('autoprewarm-stop'))
    const d = within(await screen.findByRole('dialog', { name: /Stop the automatic prewarm/ }))
    expect(d.getByText(/starts again at the next start/)).toBeInTheDocument()
    const go = d.getByTestId('autoprewarm-do-stop')
    expect(go).toBeDisabled()
    await user.type(d.getByTestId('autoprewarm-reason'), 'the disk is busy')
    expect(go).toBeDisabled()
    await user.click(d.getByTestId('autoprewarm-confirm'))
    expect(go).toBeEnabled()
    await user.click(go)
    expect(await d.findByTestId('autoprewarm-result')).toHaveTextContent(/the load was ended/)
    expect(Object.keys(getState().warmup!.loading)).toHaveLength(0)
  })

  it('previews a table against the budget before it can be saved', async () => {
    const user = userEvent.setup()
    await renderApp('/warmup?tab=tables')
    await switchOn(['keeper'])
    await user.click(await screen.findByTestId('add-table', {}, { timeout: 30_000 }))
    const d = within(await screen.findByRole('dialog', { name: /Add a table/ }))
    expect(d.getByTestId('wt-save')).toBeDisabled()
    await user.type(d.getByTestId('wt-database'), 'shop')
    await user.type(d.getByTestId('wt-table'), 'orders')
    expect(d.getByTestId('wt-save')).toBeDisabled()
    await user.click(d.getByTestId('wt-preview-btn'))
    expect(await d.findByTestId('wt-preview')).toBeInTheDocument()
  })
})
