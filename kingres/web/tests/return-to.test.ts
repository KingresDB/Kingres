// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The way back from a prerequisite: a link to a step carries the page it came from, and the page of the
// step offers "Back to <page>" while the person works there, so the trip there and back never loses them.
import { describe, expect, it } from 'vitest'
import { screen, waitFor } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { h, ref } from 'vue'
import { renderApp, renderComponent } from './helpers'
import PrereqLink from '@/components/PrereqLink.vue'
import AppDialog from '@/components/AppDialog.vue'
import { safeReturnPath, withReturn } from '@/lib/return-to'

describe('the way back from a prerequisite', () => {
  it('follows only a path of this console', () => {
    expect(safeReturnPath('/databases/reports?tab=clone')).toBe('/databases/reports?tab=clone')
    for (const bad of [
      'https://evil.example',
      '//evil.example/x',
      '/\\evil',
      'javascript:alert(1)',
      '',
      3,
      '/a\nb',
    ])
      expect(safeReturnPath(bad)).toBeNull()
  })

  it('a link to a step carries the page it came from, and a link inside the same page does not', () => {
    const here = { fullPath: '/databases/reports?tab=tables', name: 'database' }
    expect(withReturn({ name: 'settings', hash: '#settings-features' }, here)).toEqual({
      name: 'settings',
      hash: '#settings-features',
      query: { from: '/databases/reports?tab=tables' },
    })
    expect(withReturn('/tasks?state=failed', here)).toBe(
      '/tasks?state=failed&from=%2Fdatabases%2Freports%3Ftab%3Dtables',
    )
    expect(withReturn({ name: 'database' }, here)).toEqual({ name: 'database' })
    // another tab of the same page carries the way back to the tab the person was on
    expect(withReturn({ name: 'database', query: { tab: 'extensions' } }, here)).toEqual({
      name: 'database',
      query: { tab: 'extensions', from: '/databases/reports?tab=tables' },
    })
  })

  it('the page of the step says where to go back, keeps it across its sections, and takes the person back', async () => {
    const user = userEvent.setup()
    const { router } = await renderApp('/settings?from=%2Fdatabases%2Freports#settings-features', {
      user: 'admin',
    })
    const bar = await screen.findByTestId('return-bar')
    expect(bar).toHaveTextContent('Back to Database reports')
    await router.push({
      name: 'settings',
      query: router.currentRoute.value.query,
      hash: '#settings-cdc',
    })
    await router.push({ name: 'settings', hash: '#settings-replication' })
    expect(screen.getByTestId('return-bar')).toBeInTheDocument()
    await user.click(screen.getByTestId('return-link'))
    await waitFor(() => expect(router.currentRoute.value.fullPath).toBe('/databases/reports'))
    expect(screen.queryByTestId('return-bar')).toBeNull()
  })

  it('a trip there and back again does not nest the way back', () => {
    const here = {
      fullPath: '/settings?from=%2Fdatabases%2Freports#settings-features',
      name: 'settings',
    }
    expect(withReturn({ name: 'database', params: { name: 'reports' } }, here)).toEqual({
      name: 'database',
      params: { name: 'reports' },
      query: { from: '/settings#settings-features' },
    })
  })

  it('the same kind of page about another object ends the way back', async () => {
    const { router } = await renderApp('/databases/reports?from=%2Fsettings', { user: 'admin' })
    await screen.findByTestId('return-bar')
    await router.push('/databases/shop')
    await waitFor(() => expect(screen.queryByTestId('return-bar')).toBeNull())
  })

  it('a link to another site in the query shows no way back', async () => {
    await renderApp('/settings?from=https%3A%2F%2Fevil.example', { user: 'admin' })
    await screen.findAllByRole('heading', { level: 1 })
    expect(screen.queryByTestId('return-bar')).toBeNull()
  })

  it('going elsewhere ends the way back', async () => {
    const { router } = await renderApp('/settings?from=%2Fdatabases%2Freports', { user: 'admin' })
    await screen.findByTestId('return-bar')
    await router.push('/tasks')
    await waitFor(() => expect(screen.queryByTestId('return-bar')).toBeNull())
  })

  it('a role that may not open the page of the step gets the words, not a link to "forbidden"', async () => {
    const link = () => h(PrereqLink, { to: { name: 'mirrors' } }, () => 'Open Mirrors')
    await renderComponent(link, {}, { user: 'viewer' })
    expect(screen.getByText('Open Mirrors').closest('a')).toBeNull()
    expect(screen.getByTestId('prereq-not-allowed')).toHaveTextContent('Open Mirrors')
  })

  it('a role that may open it gets the link with the way back', async () => {
    const link = () => h(PrereqLink, { to: { name: 'mirrors' } }, () => 'Open Mirrors')
    await renderComponent(link, {}, { user: 'admin' })
    expect(screen.getByText('Open Mirrors').closest('a')).toHaveAttribute(
      'href',
      '/mirrors?from=/dashboard',
    )
  })

  it('a dialog closes when a link in it goes to another tab or section, even of the same page', async () => {
    const open = ref(true)
    // a plain render function: the dialog, until it asks to close
    const host = () =>
      open.value
        ? h(AppDialog, { title: 'A dialog', onClose: () => (open.value = false) }, () => 'body')
        : h('p', 'closed')
    const { router } = await renderComponent(host)
    expect(await screen.findByRole('dialog')).toBeInTheDocument()
    await router.push({ name: 'dashboard', hash: '#somewhere' })
    await waitFor(() => expect(screen.getByText('closed')).toBeInTheDocument())
  })
})
