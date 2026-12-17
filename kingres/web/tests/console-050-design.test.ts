// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The 0.5.0 console design: the search and shortcuts of the shell, the health mark, the toasts, the
// link from an alert to the page that deals with it, and the filters that are remembered.
import { afterEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { axe } from 'vitest-axe'
import { createPinia, setActivePinia } from 'pinia'
import { getState } from '@/mocks/http'
import type { Alert } from '@/api/types'
import { alertFix } from '@/lib/alert-links'
import { ICONS, GLYPH_ICON } from '@/lib/icons'
import { useToastStore } from '@/stores/toasts'
import { renderApp, hrefOf } from './helpers'

const alert = (id: number, kind: string): Alert =>
  ({
    id,
    kind,
    severity: 'warning',
    state: 'open',
    title: `Alert ${id}`,
    message: 'A message.',
    serverId: null,
    databaseName: null,
    raisedAt: new Date().toISOString(),
  }) as Alert

afterEach(() => localStorage.clear())

describe('the search (command palette)', () => {
  it('opens with Ctrl+K, finds a page by a few letters and goes there with Enter', async () => {
    const user = userEvent.setup()
    await renderApp('/dashboard')
    await screen.findByRole('heading', { level: 1, name: 'Dashboard' })
    await user.keyboard('{Control>}k{/Control}')
    const box = await screen.findByRole('combobox', { name: /search pages/i })
    await user.type(box, 'repl')
    expect(await screen.findByRole('option', { name: /Replication/ })).toBeInTheDocument()
    await user.keyboard('{Enter}')
    await screen.findByRole('heading', { level: 1, name: 'Replication' })
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('finds a database by name and has no accessibility violations while open', async () => {
    const user = userEvent.setup()
    await renderApp('/dashboard')
    await screen.findByRole('heading', { level: 1, name: 'Dashboard' })
    await user.keyboard('/')
    const box = await screen.findByRole('combobox')
    const name = getState().databases[0]!.info.name
    await user.type(box, name)
    expect(await screen.findByRole('option', { name: new RegExp(name) })).toBeInTheDocument()
    expect(await axe(document.body)).toHaveNoViolations()
  })

  it('says what to try when nothing matches', async () => {
    const user = userEvent.setup()
    await renderApp('/dashboard')
    await screen.findByRole('heading', { level: 1, name: 'Dashboard' })
    await user.keyboard('/')
    await user.type(await screen.findByRole('combobox'), 'zzzzqqq')
    expect(await screen.findByText(/Nothing matches/)).toBeInTheDocument()
  })
})

describe('the keyboard shortcuts', () => {
  it('"g" then "a" opens the alerts, "?" lists the shortcuts', async () => {
    const user = userEvent.setup()
    await renderApp('/dashboard')
    await screen.findByRole('heading', { level: 1, name: 'Dashboard' })
    await user.keyboard('ga')
    await screen.findByRole('heading', { level: 1, name: 'Alerts' })
    await user.keyboard('?')
    const dialog = await screen.findByRole('dialog', { name: /keyboard shortcuts/i })
    expect(within(dialog).getByText('Alerts')).toBeInTheDocument()
  })

  it('does not take keys typed into a field', async () => {
    const user = userEvent.setup()
    await renderApp('/alerts')
    await screen.findByRole('heading', { level: 1, name: 'Alerts' })
    const select = screen.getByLabelText('State')
    select.focus()
    await user.keyboard('gd')
    expect(screen.getByRole('heading', { level: 1, name: 'Alerts' })).toBeInTheDocument()
  })
})

describe('the top bar', () => {
  it('shows the health of the cluster on every page', async () => {
    await renderApp('/servers')
    await screen.findByRole('heading', { level: 1, name: 'Servers' })
    const mark = await screen.findByTestId('shell-health')
    expect(mark).toHaveTextContent(/Cluster (healthy|degraded|critical)/)
    expect(hrefOf(mark)).toBe('/dashboard')
  })
})

describe('toasts', () => {
  it('keeps an error until it is closed and lets the others go', () => {
    setActivePinia(createPinia())
    const store = useToastStore()
    const ok = store.push({ kind: 'ok', message: 'Done' })
    const bad = store.push({ kind: 'danger', message: 'Failed' })
    expect(store.toasts).toHaveLength(2)
    store.dismiss(ok)
    expect(store.toasts.map((t) => t.id)).toEqual([bad])
    store.clear()
    expect(store.toasts).toHaveLength(0)
  })
})

describe('the link from an alert to its page', () => {
  it('maps an alert kind to the page that deals with it', () => {
    expect(alertFix({ kind: 'ledgerChainDiverged' })?.to).toEqual({ name: 'ledger' })
    expect(alertFix({ kind: 'archiveFailing' })?.to).toEqual({
      name: 'backup',
      query: { tab: 'archive' },
    })
    expect(alertFix({ kind: 'failoverNeedsDecision' })?.to).toEqual({ name: 'replication' })
    // An alert that names its server links it in its subject line already.
    expect(alertFix({ kind: 'serverDown', serverId: 'a' })).toBeNull()
    expect(alertFix({ kind: 'serverDown' })?.to).toEqual({ name: 'servers' })
    expect(alertFix({ kind: 'somethingNewFromAFutureServer' })).toBeNull()
  })

  it('shows the link in the alert list', async () => {
    getState().alerts.unshift(alert(901, 'ledgerChainDiverged'))
    await renderApp('/alerts')
    const cell = (await screen.findAllByText('Alert 901')).find((el) => el.closest('tr'))
    const link = within(cell!.closest('tr') as HTMLElement).getByTestId('alert-fix')
    expect(hrefOf(link)).toBe('/ledger')
    expect(link).toHaveTextContent('Open Ledger')
  })
})

describe('remembered filters', () => {
  it('brings the alert filter back after a reload', async () => {
    const user = userEvent.setup()
    const first = await renderApp('/alerts')
    await user.selectOptions(await screen.findByLabelText('State'), 'resolved')
    first.unmount()
    await renderApp('/alerts')
    await waitFor(() => expect(screen.getByLabelText('State')).toHaveValue('resolved'))
  })

  it('ignores a stored value that is not a state', async () => {
    localStorage.setItem('kingres.ui.alerts.state', '<script>')
    await renderApp('/alerts')
    await waitFor(() => expect(screen.getByLabelText('State')).toHaveValue(''))
  })
})

describe('icons', () => {
  it('draw every status glyph of lib/status.ts', () => {
    for (const icon of Object.values(GLYPH_ICON)) expect(ICONS[icon].length).toBeGreaterThan(0)
  })
})

describe('the steps for a new cluster', () => {
  it('are not shown for a cluster with servers and a database', async () => {
    await renderApp('/dashboard')
    await screen.findByRole('heading', { level: 1, name: 'Dashboard' })
    await screen.findByLabelText('Summary')
    expect(screen.queryByTestId('next-steps')).toBeNull()
  })

  it('list what is missing, with a link to the page that does it', async () => {
    getState().databases.length = 0
    await renderApp('/dashboard')
    const card = await screen.findByTestId('next-steps')
    const create = within(card).getByText('Create a database').closest('li') as HTMLElement
    expect(hrefOf(within(create).getByRole('link', { name: 'Open' }))).toBe('/databases')
    expect(within(card).queryByText('Add a second server')).toBeNull()
  })
})
