// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.4.1, C06: a switch that cannot be used because objects depend on the extension shows one sentence and a closed
// list of the objects (the plpgsql switch printed 291 objects and a SQLSTATE in the table cell).
import { describe, expect, it } from 'vitest'
import { screen } from '@testing-library/vue'
import BlockerList from '@/components/extensions/BlockerList.vue'
import type { SwitchBlocker } from '@/api/types'
import { renderComponent } from './helpers'

const blocker: SwitchBlocker = {
  code: 'extensionHasDependents',
  reason: 'The extension is used by 291 objects.',
  remedy: 'Drop or change the objects that use it; there is no cascade.',
  sqlState: 'KE008',
  count: 291,
  objects: Array.from({ length: 50 }, (_, i) => `function kingres.f${i}(integer)`),
}

describe('the blockers of a switch', () => {
  it('keeps the objects and the SQLSTATE in a list that is closed', async () => {
    await renderComponent(BlockerList, { blockers: [blocker], database: 'sh' })
    expect(screen.getByText(/used by 291 objects/)).toBeVisible()
    expect(screen.getByTestId('blockers').textContent).toMatch(/291 objects\.\s+Drop/)
    const details = screen.getByTestId('blocker-details') as HTMLDetailsElement
    expect(details.open).toBe(false)
    expect(details.querySelector('summary')).toHaveTextContent('Show the 291 objects')
    expect(details).toHaveTextContent('SQLSTATE KE008')
  })
})
