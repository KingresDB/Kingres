// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Navigation and access by keyboard: tabs that stay in the URL (and keep the way back), hash targets that take the
// focus, the side navigation that marks the list a detail page belongs to, the title of the tab, and the page of a
// role that may not open a page.
import { describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { renderApp } from './helpers'
import { isWithin, pageTitle } from '@/lib/route-parents'
import { keepReturn } from '@/lib/return-to'

describe('tabs in the URL', () => {
  it('a tab change keeps the way back, and an unknown tab shows the first one', async () => {
    const user = userEvent.setup()
    const { router } = await renderApp('/backup?from=%2Fdatabases%2Freports', { user: 'admin' })
    await screen.findByTestId('return-bar')
    await user.click(await screen.findByRole('tab', { name: 'Settings' }))
    await waitFor(() => expect(router.currentRoute.value.query.tab).toBe('settings'))
    expect(router.currentRoute.value.query.from).toBe('/databases/reports')
    expect(screen.getByTestId('return-bar')).toBeInTheDocument()
    // back to the first tab: the tab leaves the address, the way back stays
    await user.click(screen.getByRole('tab', { name: 'Overview' }))
    await waitFor(() => expect(router.currentRoute.value.query.tab).toBeUndefined())
    expect(router.currentRoute.value.query.from).toBe('/databases/reports')
  })

  it('a tab change replaces the entry of the history, so Back leaves the page', async () => {
    const user = userEvent.setup()
    const { router } = await renderApp('/dashboard', { user: 'admin' })
    await router.push('/security')
    await screen.findByRole('tab', { name: /Roles/ })
    const tabs = screen.getAllByRole('tab')
    await user.click(tabs[tabs.length - 1]!)
    await waitFor(() => expect(router.currentRoute.value.query.tab).toBeTruthy())
    router.back()
    await waitFor(() => expect(router.currentRoute.value.path).toBe('/dashboard'))
  })

  it('an unknown tab value falls back to the first tab', async () => {
    await renderApp('/warmup?tab=nonsense', { user: 'admin' })
    const first = await screen.findByRole('tab', { name: 'Overview' })
    expect(first).toHaveAttribute('aria-selected', 'true')
  })

  it('keepReturn keeps only a safe way back', () => {
    expect(keepReturn({ from: '/tasks', tab: 'x' }, { tab: 'y' })).toEqual({
      tab: 'y',
      from: '/tasks',
    })
    expect(keepReturn({ from: 'https://evil.example' }, { tab: 'y' })).toEqual({ tab: 'y' })
    expect(keepReturn({}, {})).toEqual({})
  })
})

describe('hash targets take the focus', () => {
  it('a link to the server groups lands on them with the focus', async () => {
    await renderApp('/servers#server-groups', { user: 'admin' })
    await waitFor(() => expect(document.activeElement?.id).toBe('server-groups'))
    expect(document.getElementById('server-groups')).toHaveAttribute('tabindex', '-1')
  })

  it('a link to a replication group lands on it with the focus', async () => {
    await renderApp('/replication#g-1', { user: 'admin' })
    await waitFor(() => expect(document.activeElement?.id).toBe('g-1'))
    expect(document.getElementById('g-1')).toHaveAttribute('tabindex', '-1')
  })

  it('a link to a section of Settings lands on it with the focus', async () => {
    await renderApp('/settings#settings-replication', { user: 'admin' })
    await waitFor(() => expect(document.activeElement?.id).toBe('settings-replication'))
  })
})

describe('where the person is', () => {
  it('a page below a list keeps the item of the list marked in the side navigation', async () => {
    const { router } = await renderApp('/databases/reports', { user: 'admin' })
    const nav = await screen.findByRole('navigation', { name: 'Main' })
    await waitFor(() =>
      expect(within(nav).getByRole('link', { name: 'Databases' })).toHaveClass(
        'router-link-active',
      ),
    )
    expect(within(nav).getByRole('link', { name: 'Databases' })).toHaveAttribute(
      'aria-current',
      'true',
    )
    expect(within(nav).getByRole('link', { name: 'Servers' })).not.toHaveClass('router-link-active')
    await router.push('/mirrors/1/cutover')
    await waitFor(() =>
      expect(within(nav).getByRole('link', { name: 'Mirrors' })).toHaveClass('router-link-active'),
    )
    expect(within(nav).getByRole('link', { name: 'Databases' })).not.toHaveClass(
      'router-link-active',
    )
  })

  it('the tab names the database, and the page has a way up to its list', async () => {
    await renderApp('/databases/reports', { user: 'admin' })
    await screen.findByRole('heading', { level: 1 })
    await waitFor(() => expect(document.title).toBe('Database reports - KingresDB'))
    const crumbs = screen.getByRole('navigation', { name: 'Breadcrumb' })
    expect(within(crumbs).getByRole('link', { name: 'Databases' })).toBeInTheDocument()
  })

  it('knows what lies below what', () => {
    expect(isWithin('table', 'databases')).toBe(true)
    expect(isWithin('mirror-cutover', 'mirrors')).toBe(true)
    expect(isWithin('table', 'mirrors')).toBe(false)
    expect(isWithin(undefined, 'mirrors')).toBe(false)
    expect(pageTitle('Table', { name: 'd', schema: 's', table: 't' })).toBe('Table s.t')
    expect(pageTitle('Tasks', {})).toBe('Tasks')
  })
})

describe('the page of a role that may not open a page', () => {
  it('a viewer who opens a page of a higher role sees which page and which role', async () => {
    await renderApp('/logs', { user: 'viewer' })
    const page = await screen.findByTestId('forbidden-page')
    expect(page).toHaveTextContent('Logs')
    expect(screen.getByTestId('forbidden-role')).toHaveTextContent('kingres_ops')
    expect(page.closest('[role="status"]')).toHaveTextContent('with kingres_readonly')
    expect(screen.getByRole('link', { name: 'Go to the dashboard' })).toBeInTheDocument()
    await waitFor(() => expect(document.title).toBe('Not allowed - KingresDB'))
  })

  it('a link with an unknown page name still says the page is not allowed, and names no role', async () => {
    await renderApp('/forbidden?page=nonsense', { user: 'viewer' })
    expect(await screen.findByText('Your account cannot open this page.')).toBeInTheDocument()
    expect(screen.queryByTestId('forbidden-role')).toBeNull()
  })

  it('an administrator opens the same page', async () => {
    const { router } = await renderApp('/logs', { user: 'admin' })
    expect(router.currentRoute.value.name).toBe('logs')
    expect(screen.queryByTestId('forbidden-page')).toBeNull()
  })
})
