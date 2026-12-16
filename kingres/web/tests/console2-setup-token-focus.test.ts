// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// A rejected setup token leaves the focus on the token field (the Continue button that had it is disabled while the
// token is checked), and the field does not invite spell-checking or capitals on a token.
import { describe, expect, it } from 'vitest'
import { screen, waitFor } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { resetMockState } from '@/mocks/http'
import { renderApp } from './helpers'

describe('the setup token step after a rejected token', () => {
  it('has the focus on the token field', async () => {
    resetMockState({ uninitialized: true })
    const user = userEvent.setup()
    await renderApp('/', { user: null })
    const field = await screen.findByLabelText(/setup token/i)
    expect(field).toHaveAttribute('spellcheck', 'false')
    expect(field).toHaveAttribute('autocapitalize', 'off')
    await user.type(field, 'wrong-token')
    await user.click(screen.getByRole('button', { name: /continue/i }))
    await screen.findByText(/setup token rejected/i)
    await waitFor(() => expect(screen.getByLabelText(/setup token/i)).toHaveFocus())
  })
})
