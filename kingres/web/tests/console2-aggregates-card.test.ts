// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The server table of the approximate-aggregates card sits in a narrow column; its row header must not
// keep the 9em of base.css, which pushed the State badge out of view ("Not ins"). jsdom has no layout, so
// the test checks the class that lifts the minimum width.
import { describe, expect, it } from 'vitest'
import { screen } from '@testing-library/vue'
import { renderApp } from './helpers'

describe('the server table of the approximate-aggregates card', () => {
  it('has a row header that takes only the room of the server name', async () => {
    await renderApp('/databases/shop')
    const table = await screen.findByTestId('aggregates-servers')
    const heads = table.querySelectorAll('tbody th')
    expect(heads.length).toBeGreaterThan(0)
    for (const th of heads) expect(th.classList.contains('server-id')).toBe(true)
  })
})
