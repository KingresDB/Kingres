// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.4.1, C16: a rebalance run shows the percent of its task (the figure of the Tasks page) on the Rebalance page, not a second
// estimate of the status.
import { describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { mockServer } from '@/mocks/server'
import { endpoints } from '@/api/endpoints'
import { getState } from '@/mocks/http'
import { mockConfig } from '@/mocks/state'
import { renderApp } from './helpers'

describe('the progress of a rebalance run', () => {
  it('is the percent of its task', async () => {
    const user = userEvent.setup()
    await renderApp('/rebalance')
    // A third server gives the rebalance something to do (as in the rebalance tests).
    const added = await endpoints.addServer({
      address: '10.0.0.14:8091',
      setupToken: 'demo-setup-token',
      allowUnpinned: true,
    })
    await waitFor(async () => expect((await endpoints.getTask(added.id)).state).toBe('done'))
    mockConfig.taskDurationMs = 3000
    await user.click(await screen.findByRole('button', { name: /start rebalance/i }))
    await screen.findByRole('table', { name: /moves in flight/i })
    const id = getState().rebalance.taskId
    const real = getState().tasks.find((t) => t.task.id === id)!.task
    mockServer.use(
      http.get(`*/api/v1/tasks/${id}`, () =>
        HttpResponse.json({
          ...real,
          state: 'running',
          progress: { ...real.progress, percent: 44 },
        }),
      ),
    )
    await waitFor(() =>
      expect(screen.getByRole('progressbar', { name: /rebalance progress/i })).toHaveAttribute(
        'aria-valuenow',
        '44',
      ),
    )
    expect(within(document.body).getAllByText('44%').length).toBeGreaterThan(0)
  })
})
