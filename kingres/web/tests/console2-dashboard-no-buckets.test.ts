// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// A cluster whose databases have no buckets (a sharded database without distributed tables) showed
// "0 of 0 buckets fully replicated" and "of 0 buckets"; the dashboard now says that no bucket exists yet.
import { describe, expect, it } from 'vitest'
import { screen } from '@testing-library/vue'
import { getState } from '@/mocks/http'
import { renderApp } from './helpers'

describe('the dashboard of a cluster without buckets', () => {
  it('says that there are no buckets, not "0 of 0"', async () => {
    for (const d of getState().databases) d.buckets.clear()
    await renderApp('/dashboard')
    expect(await screen.findByTestId('no-buckets')).toHaveTextContent(/no buckets exist yet/i)
    expect(screen.getByTestId('kpi-under-replicated')).toHaveTextContent(/no buckets exist yet/i)
    expect(document.body.textContent).not.toMatch(/0 of 0 buckets|of 0 buckets/)
  })
  it('keeps the counts when buckets exist', async () => {
    await renderApp('/dashboard')
    expect(await screen.findByText(/buckets fully\s+replicated/i)).toBeInTheDocument()
    expect(screen.queryByTestId('no-buckets')).toBeNull()
  })
})
