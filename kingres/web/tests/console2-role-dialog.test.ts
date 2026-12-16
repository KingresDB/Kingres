// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The Create role dialog shows the description of a cluster role on a line of its own, so the name and the
// description do not run together ("kingres_adminFull control:"). jsdom has no layout: the test checks the class.
import { describe, expect, it } from 'vitest'
import { screen, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { renderApp } from './helpers'

describe('the cluster roles in the role dialog', () => {
  it('puts each description in a block element after the name', async () => {
    const user = userEvent.setup()
    await renderApp('/security')
    await user.click(await screen.findByRole('button', { name: 'Create role' }))
    const dialog = within(await screen.findByRole('dialog'))
    const box = await dialog.findByRole('checkbox', { name: /kingres_admin/ })
    const label = box.closest('label') as HTMLElement
    expect(label.querySelector('.role-description')?.textContent?.trim().length).toBeGreaterThan(0)
  })
})
