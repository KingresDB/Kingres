// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The mock server checks request bodies and query parameters against the contract, so a console that
// sends what the real server refuses fails in the tests (answer 400 `validation_failed`).
import { describe, expect, it } from 'vitest'
import { API_BASE_PATH } from '@/api/client'
import { MOCK_PASSWORD } from '@/mocks/state'
import { validateRequest } from '@/mocks/validate'

const login = (body: unknown): Promise<Response> =>
  fetch(`http://localhost${API_BASE_PATH}/auth/login`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body),
  })

describe('request validation of the mock server', () => {
  it('answers a good body (the answer is the handler\u2019s, not a validation problem)', async () => {
    const res = await login({ username: 'nobody', password: 'x' })
    expect(res.status).toBe(401)
  })

  it('answers 400 validation_failed with a problem+json body when the handler takes what the contract refuses', async () => {
    // The handler signs in (it does not look at the extra member), the contract refuses the request.
    const res = await login({
      username: 'admin',
      password: MOCK_PASSWORD,
      extra: true,
      issueToken: 'yes',
    })
    expect(res.status).toBe(400)
    expect(res.headers.get('content-type')).toContain('application/problem+json')
    const problem = await res.json()
    expect(problem.code).toBe('validation_failed')
    expect(problem.errors).toEqual(
      expect.arrayContaining([
        { field: '/extra', message: expect.any(String), code: 'unknown_field' },
        { field: '/issueToken', message: expect.any(String), code: 'type' },
      ]),
    )
  })

  it('lets the handler\u2019s own refusal stand when it has one', async () => {
    const res = await login({ username: 'admin' })
    expect(res.status).toBe(401)
  })

  it('names a missing member and a wrong type with a JSON pointer', () => {
    const url = new URL('http://localhost/api/v1/auth/login')
    expect(validateRequest('login', { username: 'admin' }, true, url)).toEqual([
      { field: '/password', message: expect.any(String), code: 'required' },
    ])
    expect(validateRequest('login', { username: 7, password: 'x' }, true, url)).toEqual([
      expect.objectContaining({ field: '/username', code: 'type' }),
    ])
    expect(validateRequest('login', { username: 'a', password: 'x' }, true, url)).toEqual([])
    expect(validateRequest('login', undefined, false, url)).toEqual([
      expect.objectContaining({ field: '', code: 'required' }),
    ])
  })

  it('checks enums, bounds and query parameters', () => {
    const url = (q: string): URL => new URL(`http://localhost/api/v1/alerts?${q}`)
    expect(validateRequest('listAlerts', undefined, false, url('limit=10'))).toEqual([])
    const bad = validateRequest('listAlerts', undefined, false, url('limit=0'))
    expect(bad).toEqual([expect.objectContaining({ field: 'limit', code: 'out_of_range' })])
    const text = validateRequest('listAlerts', undefined, false, url('limit=many'))
    expect(text).toEqual([expect.objectContaining({ field: 'limit', code: 'type' })])
  })
})
