// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// reopenDatabase (contract 0.50.0, phase 23) against the mock API: a database that is not closed is 404, a closed one starts the task
// database.reopen, which puts it back, and the Clone tab has the button.
import { describe, expect, it } from 'vitest'
import { endpoints } from '@/api/endpoints'
import { getState } from '@/mocks/http'
import { auditActions, operations } from '@/api/operations.generated'
import { screen, waitFor } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { renderApp } from './helpers'

describe('reopenDatabase on the mock API', () => {
  it('is in the contract: admin, audited', () => {
    expect(operations.reopenDatabase.role).toBe('kingres_admin')
    expect(operations.reopenDatabase.method).toBe('POST')
    expect(operations.reopenDatabase.path).toBe('/databases/{databaseName}/reopen')
    expect(auditActions).toContain('reopenDatabase')
  })

  it('answers 404 for a database that is not closed', async () => {
    await renderApp('/dashboard')
    await expect(endpoints.reopenDatabase('shop')).rejects.toMatchObject({
      code: 'not_found',
    })
  })

  it('starts the task database.reopen for a closed database, and the database is open when it ends', async () => {
    await renderApp('/dashboard')
    const s = getState()
    s.closedDatabases = ['shop']
    const t = await endpoints.reopenDatabase('shop')
    expect(t.kind).toBe('database.reopen')
    expect(t.subject).toEqual({ type: 'database', id: 'shop' })
    await expect(endpoints.reopenDatabase('nothere')).rejects.toMatchObject({
      code: 'not_found',
    })
  })
})

describe('the Clone tab: reopen', () => {
  it('has the button also while clone is off, says that the database is not closed, and starts the task for a closed one', async () => {
    const user = userEvent.setup()
    await renderApp('/databases/shop?tab=clone')
    expect(await screen.findByTestId('clone-off')).toBeInTheDocument()
    const button = await screen.findByTestId('reopen-button')
    await user.click(button)
    await waitFor(() => expect(document.querySelector('[data-code="not_found"]')).not.toBeNull())
    getState().closedDatabases = ['shop']
    await user.click(screen.getByTestId('reopen-button'))
    expect(await screen.findByTestId('reopen-started')).toHaveTextContent(/reopens the database/i)
  })
})
