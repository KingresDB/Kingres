// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.4.1, C14: an alert whose title is the raw kind (secretKeyLocationWarning) is shown with a human title.
import { describe, expect, it } from 'vitest'
import { screen } from '@testing-library/vue'
import { getState } from '@/mocks/http'
import { alertTitle } from '@/lib/status'
import type { Alert } from '@/api/types'
import { renderApp } from './helpers'

const alert = (over: Partial<Alert> = {}): Alert => ({
  id: 901,
  kind: 'secretKeyLocationWarning',
  severity: 'warning',
  state: 'open',
  title: 'secretKeyLocationWarning',
  message: 'The key lies beside the sealed files.',
  serverId: null,
  databaseName: null,
  raisedAt: new Date().toISOString(),
  ...over,
})

describe('the title of an alert', () => {
  it('keeps a human title as it is', () => {
    expect(alertTitle(alert({ title: 'Disk space is low on 10.0.0.11' }))).toBe(
      'Disk space is low on 10.0.0.11',
    )
  })
  it('replaces the raw kind by the label of the kind', () => {
    expect(alertTitle(alert())).toMatch(/key of the secrets lies beside/i)
  })
  it('makes words of a kind that has no label', () => {
    expect(
      alertTitle(alert({ kind: 'someNewKindOfAlert' as never, title: 'someNewKindOfAlert' })),
    ).toBe('Some new kind of alert')
  })
  it('is what the dashboard and the alert list show', async () => {
    getState().alerts = [alert()]
    await renderApp('/alerts')
    await screen.findAllByText(/key of the secrets lies beside/i)
    expect(screen.queryByText('secretKeyLocationWarning')).toBeNull()
  })
})
