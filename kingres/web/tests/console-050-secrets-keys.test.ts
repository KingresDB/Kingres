// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Review of 0.5.0, the low findings of the console: a secret does not stay in the open form after a failed save,
// the one-key shortcuts can be switched off (WCAG 2.1.4), and a scroll that closes a row menu gives the focus back.
import { afterEach, describe, expect, it } from 'vitest'
import { fireEvent, screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { openRowMenu, renderApp } from './helpers'

afterEach(() => localStorage.clear())

describe('a failed save of a role', () => {
  it('empties the password and the verifier', async () => {
    const user = userEvent.setup()
    await renderApp('/security')
    await user.click(await screen.findByRole('button', { name: 'Create role' }))
    const dialog = within(await screen.findByRole('dialog'))
    // "admin" exists already: the server refuses
    await user.type(dialog.getByLabelText(/^name/i), 'admin')
    await user.type(dialog.getByLabelText('Password'), 'a-long-secret')
    await user.click(dialog.getByRole('button', { name: /^create role$/i }))
    await waitFor(() => expect(screen.getAllByRole('alert').length).toBeGreaterThan(0))
    await waitFor(() => expect(dialog.getByLabelText('Password')).toHaveValue(''))
    expect(dialog.getByLabelText(/verifier/i)).toHaveValue('')
  })
})

describe('the shortcuts of one key', () => {
  it('can be switched off in the shortcut list and stay off', async () => {
    const user = userEvent.setup()
    await renderApp('/dashboard')
    await screen.findByRole('heading', { level: 1, name: 'Dashboard' })
    await user.keyboard('?')
    const dialog = await screen.findByRole('dialog', { name: /keyboard shortcuts/i })
    await user.click(within(dialog).getByTestId('single-key-shortcuts'))
    await waitFor(() => expect(localStorage.getItem('kingres.ui.single-key-shortcuts')).toBe('off'))
    await user.click(within(dialog).getByRole('button', { name: 'Close' }))
    await user.keyboard('?')
    expect(screen.queryByRole('dialog')).toBeNull()
    await user.keyboard('ga')
    expect(screen.getByRole('heading', { level: 1, name: 'Dashboard' })).toBeInTheDocument()
    // Ctrl K is not a one-key shortcut
    await user.keyboard('{Control>}k{/Control}')
    expect(await screen.findByRole('dialog')).toBeInTheDocument()
  })
})

describe('the row menu', () => {
  it('gives the focus back to its button when a scroll closes it', async () => {
    const user = userEvent.setup()
    await renderApp('/servers')
    const row = await screen.findByTestId('server-row-10.0.0.12')
    await openRowMenu(user, row)
    const menu = await screen.findByRole('menu')
    const item = within(menu).getAllByRole('menuitem')[0]!
    await waitFor(() => expect(item).toHaveFocus())
    await fireEvent.scroll(window)
    await waitFor(() => expect(screen.queryByRole('menu')).toBeNull())
    await waitFor(() =>
      expect(within(row).getByRole('button', { name: /^actions for/i })).toHaveFocus(),
    )
  })
})
