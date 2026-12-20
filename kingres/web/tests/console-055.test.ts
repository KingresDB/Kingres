// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Fixes of 0.5.5 (console bugs found on the 0.5.4 build).
import { describe, expect, it } from 'vitest'
import { screen, within } from '@testing-library/vue'
import { http, HttpResponse } from 'msw'
import { getState } from '@/mocks/http'
import { seedMirror } from '@/mocks/cdc'
import { mockServer } from '@/mocks/server'
import { renderApp } from './helpers'

describe('B1: the Servers card of Mirrors', () => {
  it('lists a server whose drivers are null instead of throwing', async () => {
    seedMirror(getState())
    mockServer.use(
      http.get('*/api/v1/cdc/servers', () =>
        HttpResponse.json({
          items: [
            {
              serverId: 'srv-1',
              packageVersion: '0.5.4',
              runtime: null,
              drivers: null,
              socket: null,
              runners: [],
              freeMemoryBytes: null,
            },
          ],
        }),
      ),
    )
    await renderApp('/mirrors')
    const card = within(await screen.findByTestId('cdc-servers'))
    expect(await card.findByText('srv-1')).toBeInTheDocument()
    expect(card.getByText('none')).toBeInTheDocument()
  })
})
