// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.4.1, C05: the failover status of a server that sends `groups: null` (Go nil slice) after a restore of the
// preferred primaries finished must not break the progress panel ("e.groups is not iterable").
import { describe, expect, it, vi } from 'vitest'
import { screen, waitFor } from '@testing-library/vue'
import { http, HttpResponse } from 'msw'
import { mockServer } from '@/mocks/server'
import { endpoints } from '@/api/endpoints'
import { renderApp } from './helpers'

const running = (groups: unknown) => ({
  state: 'running',
  phase: 'promoting',
  kind: 'restorePreferredPrimaries',
  trigger: 'manual',
  taskId: null,
  serverId: null,
  startedAt: new Date().toISOString(),
  needsDecision: null,
  groups,
  cancellable: false,
  lastReport: null,
})

describe('a failover status with null lists', () => {
  it('is read as empty lists', async () => {
    mockServer.use(http.get('*/api/v1/failover', () => HttpResponse.json(running(null))))
    const status = await endpoints.getFailoverStatus()
    expect(status.groups).toEqual([])
    expect(status.needsDecision).toEqual([])
  })

  it('does not break the progress panel, and the panel is shown', async () => {
    const errors = vi.spyOn(console, 'error').mockImplementation(() => {})
    mockServer.use(http.get('*/api/v1/failover', () => HttpResponse.json(running(null))))
    await renderApp('/replication')
    await screen.findByTestId('failover-progress')
    // The next poll and the watcher have run on the null answer.
    await waitFor(() => expect(screen.getByTestId('failover-state')).toBeInTheDocument())
    const text = errors.mock.calls.map((c) => c.map(String).join(' ')).join('\n')
    expect(text).not.toMatch(/not iterable|reading 'length'|reading 'find'/)
    errors.mockRestore()
  })
})
