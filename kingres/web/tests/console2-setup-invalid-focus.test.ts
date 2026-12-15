// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Pressing "Create cluster" on an incomplete form puts the focus on the first field that has an error.
import { describe, expect, it } from 'vitest'
import { screen, waitFor } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { resetMockState } from '@/mocks/http'
import { renderApp } from './helpers'

describe('the create form of the setup wizard', () => {
  it('focuses the first invalid field after a refused submit', async () => {
    resetMockState({ uninitialized: true })
    const user = userEvent.setup()
    await renderApp('/', { user: null })
    await user.type(await screen.findByLabelText(/setup token/i), 'demo-setup-token')
    await user.click(screen.getByRole('button', { name: /continue/i }))
    await user.click(await screen.findByRole('button', { name: /^create new cluster$/i }))
    await user.click(await screen.findByRole('button', { name: /^create cluster$/i }))
    await waitFor(() => expect(screen.getByLabelText(/cluster name/i)).toHaveFocus())
    expect(screen.getByLabelText(/cluster name/i)).toHaveAttribute('aria-invalid', 'true')
  })
})
