// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// A mirror is addressed by an integer: a path with anything else is a page that is not found, and no request
// with the id "NaN" is sent to the server.
import { afterEach, describe, expect, it } from 'vitest'
import { screen } from '@testing-library/vue'
import { mockServer } from '@/mocks/server'
import { renderApp } from './helpers'

afterEach(() => mockServer.events.removeAllListeners())

describe('a mirror path with an id that is not an integer', () => {
  it.each(['/mirrors/nope', '/mirrors/nope/cutover', '/mirrors/1.5'])(
    '%s is not found and asks the server nothing about it',
    async (path) => {
      const asked: string[] = []
      mockServer.events.on('request:start', ({ request }) =>
        asked.push(new URL(request.url).pathname),
      )
      await renderApp(path)
      expect(await screen.findByRole('heading', { name: /not found/i })).toBeInTheDocument()
      expect(asked.filter((p) => p.includes('/cdc/mirrors/'))).toEqual([])
    },
  )
})
