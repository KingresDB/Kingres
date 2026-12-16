// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// On a console that does not reach the server over TLS every mirror call is refused with 403 insecure_transport.
// The page asks once, says what is needed, and neither asks for the sources and servers nor polls again.
import { afterEach, describe, expect, it } from 'vitest'
import { screen, within } from '@testing-library/vue'
import { http, HttpResponse } from 'msw'
import { getState } from '@/mocks/http'
import { mockServer } from '@/mocks/server'
import { keys } from '@/api/queries'
import { renderApp } from './helpers'

afterEach(() => {
  mockServer.events.removeAllListeners()
  mockServer.resetHandlers()
})

describe('the Mirrors page without TLS', () => {
  it('shows one explanation and makes one failing call', async () => {
    getState().settings.cdc!.enabled = true
    const asked: string[] = []
    mockServer.events.on('request:start', ({ request }) => {
      const p = new URL(request.url).pathname
      if (p.includes('/cdc/')) asked.push(p)
    })
    mockServer.use(
      http.all('*/api/v1/cdc/*', () =>
        HttpResponse.json(
          { type: 'x', title: 'x', status: 403, code: 'insecure_transport', requestId: 'r' },
          { status: 403, headers: { 'Content-Type': 'application/problem+json' } },
        ),
      ),
    )
    await renderApp('/mirrors')
    const note = within(await screen.findByTestId('mirrors-needs-tls'))
    expect(note.getByText(/need a connection over TLS/i)).toBeInTheDocument()
    expect(screen.queryByTestId('cdc-servers')).toBeNull()
    expect(asked).toEqual(['/api/v1/cdc/mirrors'])
  })

  it('does not ask again later: the list stops polling after the refusal', async () => {
    getState().settings.cdc!.enabled = true
    mockServer.use(
      http.all('*/api/v1/cdc/*', () =>
        HttpResponse.json(
          { type: 'x', title: 'x', status: 403, code: 'insecure_transport', requestId: 'r' },
          { status: 403, headers: { 'Content-Type': 'application/problem+json' } },
        ),
      ),
    )
    const { queryClient } = await renderApp('/mirrors')
    await screen.findByTestId('mirrors-needs-tls')
    const query = queryClient.getQueryCache().find({ queryKey: keys.cdcMirrors })!
    expect(query.state.status).toBe('error')
    // What the observer would arm now: a number means the page asks again every POLL.normal.
    const interval = query.observers.map((o) => {
      const r = o.options.refetchInterval
      return typeof r === 'function' ? r(query) : r
    })
    expect(interval).toEqual([false])
  })
})
