// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.4.1, C09: a GET that answers 503 must not say that the audit log cannot be written (only a change has that
// cause), and a read that keeps failing is asked for less and less often.
import { describe, expect, it } from 'vitest'
import { http, HttpResponse } from 'msw'
import { mockServer } from '@/mocks/server'
import { endpoints } from '@/api/endpoints'
import { describeProblem } from '@/api/problem'
import { backedOff, every } from '@/api/queries'

const unavailable = () =>
  HttpResponse.json(
    {
      type: 'about:blank',
      title: 'Service unavailable',
      status: 503,
      code: 'service_unavailable',
      detail: 'The role of this session cannot be checked.',
    },
    { status: 503, headers: { 'content-type': 'application/problem+json' } },
  )

async function failure(call: () => Promise<unknown>): Promise<unknown> {
  try {
    await call()
  } catch (e) {
    return e
  }
  throw new Error('the call did not fail')
}

describe('a 503', () => {
  it('of a read does not name the audit log', async () => {
    mockServer.use(http.get('*/api/v1/cluster', unavailable))
    const view = describeProblem(await failure(() => endpoints.getCluster()))
    expect(view.code).toBe('service_unavailable')
    expect(view.message).not.toMatch(/audit log/i)
    expect(view.message).toMatch(/role of this session cannot be checked/)
  })

  it('of a change names the audit log as one cause', async () => {
    mockServer.use(http.post('*/api/v1/roles', unavailable))
    const view = describeProblem(
      await failure(() => endpoints.createRole({ name: 'x', canLogin: false } as never)),
    )
    expect(view.message).toMatch(/audit log cannot be written/i)
    expect(view.message).toMatch(/nothing was changed/i)
  })
})

describe('the interval of a read that fails', () => {
  it('grows with each failure and stops at one minute', () => {
    expect(backedOff(10_000, 0)).toBe(10_000)
    expect(backedOff(10_000, 1)).toBe(20_000)
    expect(backedOff(10_000, 2)).toBe(40_000)
    expect(backedOff(10_000, 3)).toBe(60_000)
    expect(backedOff(3_000, 30)).toBe(60_000)
  })

  it('every() keeps its interval while the read works and backs off when it fails', () => {
    expect(every(10_000)({ state: { error: null, status: 'success' } })).toBe(10_000)
    expect(
      every(10_000)({ state: { error: new Error('x'), status: 'error', errorUpdateCount: 2 } }),
    ).toBe(40_000)
  })
})

describe('a 409 server_unreachable', () => {
  it('stops the polling of the read (the dead server gives the same answer)', async () => {
    const { ApiError } = await import('@/api/problem')
    const error = new ApiError({
      type: 'about:blank',
      title: 'Unreachable',
      status: 409,
      code: 'server_unreachable',
    })
    expect(every(10_000)({ state: { error, status: 'error', errorUpdateCount: 1 } })).toBe(false)
  })
})
