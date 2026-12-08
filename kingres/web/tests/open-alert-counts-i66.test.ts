// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Issue 66 (contract 0.53.0): the open alert counts of the overview span all servers. The banner and the dashboard show them, and
// say that they may be incomplete (naming the servers) when the count of a server is missing.
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor } from '@testing-library/vue'
import { getState } from '@/mocks/http'
import { mockConfig } from '@/mocks/state'
import { overview } from '@/mocks/state'
import type { Alert } from '@/api/types'
import { calmClocks, renderApp } from './helpers'

const alert = (id: number, severity: Alert['severity'], state: Alert['state'] = 'open'): Alert => ({
  id,
  kind: 'certificateRenewalFailed',
  severity,
  state,
  title: `Alert ${id}`,
  message: 'm',
  serverId: '10.0.0.12',
  databaseName: null,
  raisedAt: new Date().toISOString(),
})

beforeEach(calmClocks)
afterEach(() => {
  mockConfig.partial = null
})

describe('open alert counts (contract 0.53.0)', () => {
  it('the mock counts only open alerts, per severity, and is complete by default', () => {
    getState().alerts = [
      alert(1, 'critical'),
      alert(2, 'critical', 'acknowledged'),
      alert(3, 'warning'),
      alert(4, 'warning', 'resolved'),
      alert(5, 'info'),
    ]
    const o = overview(getState()).openAlerts
    expect(o).toEqual({ critical: 1, warning: 1, info: 1 })
  })

  it('the banner shows the counts and no incomplete notice while every server answered', async () => {
    getState().alerts = [alert(1, 'critical'), alert(2, 'warning'), alert(3, 'warning')]
    await renderApp('/dashboard')
    expect(await screen.findByTestId('banner-alerts')).toHaveTextContent('1 critical, 2 warning')
    expect(screen.queryByTestId('banner-alerts-partial')).toBeNull()
    const kpi = await screen.findByTestId('kpi-open-alerts')
    expect(kpi).toHaveTextContent('3')
    expect(kpi).toHaveTextContent('1 critical, 2 warning, 0 info, over all servers')
    expect(screen.queryByTestId('partial-notice')).toBeNull()
  })

  it('names the servers whose count is missing, in the banner and on the dashboard', async () => {
    getState().alerts = [alert(1, 'warning')]
    mockConfig.partial = [{ serverId: '10.0.0.13', reason: 'timeout' }]
    await renderApp('/dashboard')
    const note = await screen.findByTestId('banner-alerts-partial')
    expect(note).toHaveTextContent('may be incomplete')
    expect(note).toHaveTextContent('10.0.0.13')
    expect(note).toHaveTextContent('did not answer in time')
    const kpi = await screen.findByTestId('kpi-open-alerts')
    await waitFor(() => expect(kpi).toHaveTextContent('The count is incomplete'))
    expect(kpi).toHaveTextContent('10.0.0.13')
  })

  it('says it may be incomplete even when every count that came is zero', async () => {
    getState().alerts = []
    mockConfig.partial = [{ serverId: '10.0.0.13', reason: 'refused' }]
    await renderApp('/dashboard')
    expect(await screen.findByTestId('banner-alerts-partial')).toBeInTheDocument()
    expect(screen.queryByTestId('banner-alerts')).toBeNull()
  })

  it('a statistics account sees the total and that it may be too low', async () => {
    getState().alerts = [alert(1, 'critical'), alert(2, 'info')]
    mockConfig.partial = [{ serverId: '10.0.0.13', reason: 'unreachable' }]
    await renderApp('/dashboard', { user: 'metrics' })
    const summary = await screen.findByTestId('cluster-summary')
    await waitFor(() => expect(summary).toHaveTextContent('Open alerts2'))
    expect(await screen.findByTestId('summary-alerts-partial')).toHaveTextContent('May be too low')
  })
})
