// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Issue 129: pg_trgm finds nothing in text that is not ASCII in a database of the C character type; the Extensions tab says so beside it.
import { describe, expect, it } from 'vitest'
import { screen, within } from '@testing-library/vue'
import { getState } from '@/mocks/http'
import { registry } from '@/mocks/extensions'
import { renderApp } from './helpers'

const addTrigrams = () => {
  if (!registry.some((e) => e.name === 'pg_trgm'))
    registry.push({ ...registry.find((e) => e.name === 'plpgsql')!, name: 'pg_trgm' })
}
const row = () => screen.findByTestId('ext-pg_trgm', {}, { timeout: 30_000 })

describe('pg_trgm and the locale of a database', () => {
  it('warns in a database of the C character type', async () => {
    addTrigrams()
    const db = getState().databases.find((d) => d.info.name === 'reports')!
    db.info.general.lcCtype = 'C'
    await renderApp('/databases/reports?tab=extensions')
    expect(await within(await row()).findByTestId('trgm-locale')).toHaveTextContent(/C\.utf8/)
  })

  it('says nothing with a UTF-8 character type', async () => {
    addTrigrams()
    await renderApp('/databases/shop?tab=extensions')
    expect(within(await row()).queryByTestId('trgm-locale')).not.toBeInTheDocument()
  })
})
