// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Issue 120: a move of the manager that waits for a decision can be given up from the console, with the whole reason shown, until the standby is
// promoted (the server refuses it after that).
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { createPinia } from 'pinia'
import { renderApp, signInAs } from './helpers'
import { mockServer } from '@/mocks/server'

const reason = `The failover of the map group could lose data (possible): ${'the last check is too old to say. '.repeat(12)}Nothing is lost when server 10.0.0.11 is brought back and this move is given up.`

async function answer(groupState: string): Promise<void> {
  const { http, HttpResponse } = await import('msw')
  mockServer.use(
    http.get('*/api/v1/failover', () =>
      HttpResponse.json({
        state: 'paused',
        phase: 'bootstrap',
        kind: 'failover',
        trigger: 'manual',
        taskId: null,
        serverId: '10.0.0.11',
        startedAt: '2026-12-27T10:00:00Z',
        pausedReason: reason,
        needsDecision: [{ code: 'failoverNeedsDecision', shardGroupId: 0, message: reason }],
        groups: [{ shardGroupId: 0, state: groupState, fromServerId: '10.0.0.11' }],
        cancellable: false,
        lastReport: null,
      }),
    ),
  )
}

describe('a move of the manager that waits for a decision', () => {
  beforeEach(async () => {
    await signInAs(createPinia())
  })

  it('offers to give it up and shows the way that loses nothing', async () => {
    await answer('paused')
    const user = userEvent.setup()
    await renderApp('/servers')
    const waiting = await screen.findByTestId('waiting-for-you', {}, { timeout: 30_000 })
    expect(within(waiting).getByTestId('paused-reason')).toHaveTextContent(
      /nothing is lost when server 10\.0\.0\.11 is brought back/i,
    )
    await user.click(screen.getByTestId('abandon-bootstrap'))
    expect(
      await screen.findByRole('dialog', { name: /give up the move of the manager/i }),
    ).toBeInTheDocument()
  })

  it('does not offer it once the standby is promoted', async () => {
    await answer('promoted')
    await renderApp('/servers')
    await screen.findByTestId('waiting-for-you', {}, { timeout: 30_000 })
    expect(screen.queryByTestId('abandon-bootstrap')).not.toBeInTheDocument()
  })
})
