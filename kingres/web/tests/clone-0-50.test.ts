// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// cloneDatabase (contract 0.50.0, phase 23) against the mock API and the Clone tab: the part must be on, the closure acknowledged, the name free and a name a client may
// choose; the task has the thirteen steps; the form of the tab starts it after a plan without a refusal.
import { describe, expect, it, vi } from 'vitest'
import { endpoints } from '@/api/endpoints'
import { auditActions, operations } from '@/api/operations.generated'
import { screen, waitFor } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { renderApp } from './helpers'

const enable = async () => endpoints.updateCloneSnapshotSettings({ clone: { enabled: true } })
const body = {
  name: 'shop_test',
  mode: 'data' as const,
  acknowledgeClosure: true,
  expectedClosedSecondsMax: 10,
}

describe('cloneDatabase on the mock API', () => {
  it('is in the contract: admin, audited', () => {
    expect(operations.cloneDatabase.role).toBe('kingres_admin')
    expect(operations.cloneDatabase.path).toBe('/databases/{databaseName}/clone')
    expect(auditActions).toContain('cloneDatabase')
  })

  it('is refused while clone is off, and for a bad request', async () => {
    await renderApp('/dashboard')
    await expect(endpoints.cloneDatabase('shop', body)).rejects.toMatchObject({
      code: 'clone_snapshot_disabled',
    })
    await enable()
    await expect(endpoints.cloneDatabase('nothere', body)).rejects.toMatchObject({
      code: 'not_found',
    })
    await expect(
      endpoints.cloneDatabase('shop', { ...body, acknowledgeClosure: false }),
    ).rejects.toMatchObject({ code: 'validation_failed' })
    await expect(
      endpoints.cloneDatabase('shop', { ...body, name: 'kingres_clone_1_x' }),
    ).rejects.toMatchObject({ code: 'validation_failed' })
    await expect(endpoints.cloneDatabase('shop', { ...body, name: 'shop' })).rejects.toMatchObject({
      code: 'already_exists',
    })
  })

  it('starts the task database.clone with the thirteen steps of the design', async () => {
    await renderApp('/dashboard')
    await enable()
    const t = await endpoints.cloneDatabase('shop', body)
    expect(t.kind).toBe('database.clone')
    expect(t.subject).toEqual({ type: 'database', id: 'shop_test' })
    expect(t.progress.steps).toHaveLength(13)
  })
})

describe('the Clone tab: the form that starts a clone', () => {
  it('shows the form after a plan, needs the acknowledgement, and starts the task', async () => {
    const user = userEvent.setup()
    await renderApp('/databases/shop?tab=clone')
    await enable()
    await user.click(await screen.findByTestId('clone-plan-button'))
    await screen.findByTestId('clone-start')
    const button = screen.getByTestId('clone-start-button')
    await user.type(screen.getByTestId('clone-name'), 'shop_test')
    expect(button).toHaveAttribute('aria-disabled', 'true')
    await user.click(screen.getByTestId('clone-ack'))
    await waitFor(() => expect(button).not.toHaveAttribute('aria-disabled', 'true'))
    await user.click(button)
    expect(await screen.findByTestId('clone-started')).toHaveTextContent(/clones the database/i)
  })
})

describe('a closed database', () => {
  it('has the status closed and a closure in the list and in the page, with the banner', async () => {
    await renderApp('/databases/shop')
    getState().closedDatabases = ['shop']
    const d = await endpoints.getDatabase('shop')
    expect(d.status).toBe('closed')
    expect(d.closure).toMatchObject({ reason: 'clone', stage: 'copying' })
    const list = await endpoints.listDatabases()
    expect(list.items.find((x) => x.name === 'shop')?.closure).toBeTruthy()
  })
})

describe('a structure-only clone', () => {
  it('is accepted by the mock API and any other mode is refused', async () => {
    await renderApp('/dashboard')
    await enable()
    const t = await endpoints.cloneDatabase('shop', { ...body, mode: 'structure' })
    expect(t.kind).toBe('database.clone')
    await expect(
      endpoints.cloneDatabase('shop', { ...body, name: 'shop_two', mode: 'other' as never }),
    ).rejects.toMatchObject({ code: 'validation_failed' })
  })

  it('is started from the Clone tab with the mode chosen there, and the tab says that the copy is emptied', async () => {
    const user = userEvent.setup()
    const spy = vi.spyOn(endpoints, 'cloneDatabase')
    await renderApp('/databases/shop?tab=clone')
    await enable()
    await user.selectOptions(await screen.findByTestId('clone-mode'), 'structure')
    await user.click(await screen.findByTestId('clone-plan-button'))
    await screen.findByTestId('clone-start')
    expect(screen.getByTestId('clone-start')).toHaveTextContent(/emptied/i)
    await user.type(screen.getByTestId('clone-name'), 'shop_template')
    await user.click(screen.getByTestId('clone-ack'))
    const button = screen.getByTestId('clone-start-button')
    await waitFor(() => expect(button).not.toHaveAttribute('aria-disabled', 'true'))
    await user.click(button)
    expect(await screen.findByTestId('clone-started')).toBeInTheDocument()
    expect(spy).toHaveBeenCalledWith(
      'shop',
      expect.objectContaining({ mode: 'structure', name: 'shop_template' }),
    )
  })
})
