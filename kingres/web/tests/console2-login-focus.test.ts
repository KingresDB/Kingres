// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// A failed sign-in empties the password and puts the focus on that field, so the person can retype at once (the
// button that had the focus is disabled while the request runs, and the focus went to the page body).
import { describe, expect, it } from 'vitest'
import { screen, waitFor } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { renderApp } from './helpers'

describe('the sign-in page after a refused sign-in', () => {
  it('has the focus on the empty password field', async () => {
    const user = userEvent.setup()
    await renderApp('/login', { user: null })
    await user.type(await screen.findByLabelText(/user name/i), 'admin')
    await user.type(screen.getByLabelText('Password'), 'wrong-password')
    await user.click(screen.getByRole('button', { name: /^sign in$/i }))
    await screen.findByText(/not correct/i)
    const password = screen.getByLabelText('Password')
    await waitFor(() => expect(password).toHaveFocus())
    expect(password).toHaveValue('')
  })
})
