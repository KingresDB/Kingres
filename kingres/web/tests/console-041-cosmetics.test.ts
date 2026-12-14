// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// 0.4.1, C25: the small things. No raw option name, no "cluster cluster", no "(fixed)" after "n/a", the Dashboard first in
// the menu, and one form of the action "Fail over".
import { describe, expect, it } from 'vitest'
import { screen, within } from '@testing-library/vue'
import { taskSubjectText } from '@/lib/status'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { mockConfig, silenceServer } from '@/mocks/state'
import { openRowMenu, renderApp } from './helpers'

describe('words', () => {
  it('says the subject of a task of the whole cluster once', () => {
    expect(taskSubjectText({ type: 'cluster', id: 'cluster' })).toBe('cluster')
    expect(taskSubjectText({ type: 'table', id: 'shop/public.notes' })).toBe(
      'table shop/public.notes',
    )
  })
})

describe('the console', () => {
  it('has the Dashboard first in the menu, and Extensions and Upgrade with the settings', async () => {
    await renderApp('/dashboard')
    const nav = await screen.findByRole('navigation', { name: /main|cluster|menu/i })
    const names = within(nav)
      .getAllByRole('link')
      .map((a) => a.textContent?.trim())
    expect(names[0]).toBe('Dashboard')
    expect(names.indexOf('Extensions')).toBeGreaterThan(names.indexOf('Settings'))
    expect(names.indexOf('Upgrade')).toBeGreaterThan(names.indexOf('Extensions'))
  })

  it('shows the strategy of the cluster setting in words on the Rebalance page', async () => {
    await renderApp('/rebalance')
    const select = await screen.findByLabelText('Strategy')
    expect(within(select).getAllByRole('option')[0]).toHaveTextContent(
      /The cluster setting \(by (bucket count|disk size)\)/,
    )
  })

  it('has the same name on the Fail over action of a live and of a dead server', async () => {
    const user = userEvent.setup()
    silenceServer(getState(), '10.0.0.13', Date.now() - mockConfig.failureMs - 1000)
    await renderApp('/servers')
    // A live server has the action in its menu, a dead one as a button of its own: the same words.
    const live = await screen.findByTestId('server-row-10.0.0.11')
    await openRowMenu(user, live)
    const names = [
      ...(await screen.findAllByRole('menuitem', { name: /fail ?over/i })),
      ...screen.getAllByRole('button', { name: /^fail ?over$/i }),
    ].map((b) => b.textContent?.trim())
    expect(new Set(names)).toEqual(new Set(['Fail over']))
    expect(names.length).toBe(2)
  })
})
