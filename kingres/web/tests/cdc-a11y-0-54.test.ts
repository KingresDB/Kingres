// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Accessibility of the pages of mirrors (contract 0.54.0, phase 25): each state renders, logs no Vue warning or error and has no axe
// violation (colour contrast cannot be computed in jsdom; tokens-contrast.test.ts covers the colours).
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { configureAxe } from 'vitest-axe'
import { getState } from '@/mocks/http'
import { plantTruncate, seedMirror } from '@/mocks/cdc'
import { renderApp, settled } from './helpers'

const axe = configureAxe({ rules: { 'color-contrast': { enabled: false } } })

describe('the pages of mirrors', () => {
  let errors: ReturnType<typeof vi.spyOn>
  let warnings: ReturnType<typeof vi.spyOn>
  beforeEach(() => {
    errors = vi.spyOn(console, 'error').mockImplementation(() => {})
    warnings = vi.spyOn(console, 'warn').mockImplementation(() => {})
  })
  afterEach(() => {
    errors.mockRestore()
    warnings.mockRestore()
  })
  const clean = async (container: Element) => {
    await settled()
    expect(await axe(container)).toHaveNoViolations()
    expect(errors).not.toHaveBeenCalled()
    expect(warnings).not.toHaveBeenCalled()
  }

  it('the Off state', async () => {
    const { container } = await renderApp('/mirrors')
    await screen.findByTestId('mirrors-off')
    await clean(container)
  })

  it('the Empty state with the set-up open', async () => {
    getState().settings.cdc!.enabled = true
    const { container } = await renderApp('/mirrors')
    await userEvent.setup().click(await screen.findByTestId('mirrors-setup'))
    await screen.findByTestId('mirror-setup')
    await clean(container)
  })

  it('the list with a mirror', async () => {
    seedMirror(getState())
    const { container } = await renderApp('/mirrors')
    await screen.findByText('shop-copy')
    await clean(container)
  })

  it('a mirror with a table blocked by a truncate and a reference table', async () => {
    const { mirrorId } = seedMirror(getState(), {
      tables: [
        { schema: 'public', table: 'orders' },
        { schema: 'public', table: 'countries', kind: 'reference' },
      ],
    })
    plantTruncate(getState(), mirrorId, 'public', 'orders')
    const { container } = await renderApp(`/mirrors/${mirrorId}`)
    await screen.findByTestId('mt-truncated-public.orders')
    await waitFor(() => expect(screen.getAllByTestId('cdc-reference-note').length).toBe(2))
    await clean(container)
  })

  it('the cutover page with a plan', async () => {
    const { mirrorId } = seedMirror(getState())
    const { container } = await renderApp(`/mirrors/${mirrorId}/cutover`)
    await userEvent.setup().click(await screen.findByTestId('cutover-plan'))
    await screen.findByTestId('cutover-plan-report')
    await clean(container)
  })
})
