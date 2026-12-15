// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The Alerts page asks the server for the state and the severity it is filtered on (the contract has both
// parameters), so an open alert that lies behind many resolved ones is found without loading every page.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import type { Alert } from '@/api/types'
import { calmClocks, renderApp } from './helpers'

beforeEach(calmClocks)

const alert = (id: number, over: Partial<Alert>): Alert => ({
  id,
  kind: 'diskSpaceLow',
  severity: 'warning',
  state: 'resolved',
  title: `Alert ${id}`,
  message: 'A message.',
  serverId: null,
  databaseName: null,
  raisedAt: new Date().toISOString(),
  ...over,
})

describe('the alert filters', () => {
  it('finds an open alert that lies behind more than one page of resolved ones', async () => {
    const s = getState()
    s.alerts = [
      ...Array.from({ length: 120 }, (_, i) => alert(9000 + i, {})),
      alert(9500, { state: 'open', title: 'The one that is open' }),
    ]
    await renderApp('/alerts')
    await screen.findAllByText('Alert 9000')
    await userEvent.selectOptions(screen.getByLabelText('State'), 'open')
    expect(await screen.findByText('The one that is open')).toBeInTheDocument()
    expect(screen.queryByText('Alert 9000')).toBeNull()
  })

  it('filters on severity at the server too', async () => {
    getState().alerts = [
      ...Array.from({ length: 120 }, (_, i) => alert(9000 + i, { state: 'open' })),
      alert(9500, { state: 'open', severity: 'critical', title: 'The critical one' }),
    ]
    await renderApp('/alerts')
    await screen.findAllByText('Alert 9000')
    await userEvent.selectOptions(screen.getByLabelText('Severity'), 'critical')
    await waitFor(() => expect(screen.getByText('The critical one')).toBeInTheDocument())
    expect(screen.queryByText('Alert 9000')).toBeNull()
  })
})
