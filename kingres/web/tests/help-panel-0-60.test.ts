// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The help beside a page: the Help button, the key "h", Escape, what is remembered, the tab that is open shown first,
// and the sheet on a narrow screen.
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { resetHelpPanel } from '@/composables/useHelpPanel'
import { renderApp } from './helpers'

const KEY = 'kingres.ui.help-panel'

beforeEach(() => {
  localStorage.clear()
  resetHelpPanel()
})
afterEach(() => {
  vi.unstubAllGlobals()
  resetHelpPanel()
})

function narrowScreen(): void {
  vi.stubGlobal('matchMedia', (query: string) => ({
    matches: query.includes('max-width: 860px'),
    media: query,
    addEventListener: () => undefined,
    removeEventListener: () => undefined,
  }))
  resetHelpPanel()
}

describe('the help panel', () => {
  it('is closed at first, opens with the Help button and says what the page is for', async () => {
    const user = userEvent.setup()
    await renderApp('/servers')
    await screen.findByRole('heading', { level: 1, name: 'Servers' })
    expect(screen.queryByTestId('page-help')).toBeNull()
    const button = screen.getByTestId('page-help-button')
    expect(button).toHaveAttribute('aria-expanded', 'false')
    await user.click(button)
    const panel = await screen.findByTestId('page-help')
    expect(button).toHaveAttribute('aria-expanded', 'true')
    expect(panel).toHaveAccessibleName('Help: Servers')
    // a side panel on a wide screen, not a dialog
    expect(panel).not.toHaveAttribute('role', 'dialog')
    expect(await within(panel).findByText('What this page is for')).toBeInTheDocument()
    expect(within(panel).getByText('Common tasks')).toBeInTheDocument()
    expect(localStorage.getItem(KEY)).toBe('open')
  })

  it('opens and closes with the key h, and the shortcut is in the list', async () => {
    const user = userEvent.setup()
    await renderApp('/alerts')
    await screen.findByRole('heading', { level: 1, name: 'Alerts' })
    await user.keyboard('h')
    await screen.findByTestId('page-help')
    await user.keyboard('h')
    await waitFor(() => expect(screen.queryByTestId('page-help')).toBeNull())
    await user.keyboard('?')
    const dialog = await screen.findByRole('dialog', { name: 'Keyboard shortcuts' })
    expect(
      within(dialog).getByText('Show or hide the help for the page you are on'),
    ).toBeInTheDocument()
  })

  it('does not take the key h while the person is typing', async () => {
    const user = userEvent.setup()
    await renderApp('/databases')
    await screen.findByRole('heading', { level: 1, name: 'Databases' })
    const field = document.createElement('input')
    document.body.append(field)
    field.focus()
    await user.keyboard('h')
    expect(screen.queryByTestId('page-help')).toBeNull()
    field.remove()
  })

  it('closes with Escape and gives the focus back to the Help button', async () => {
    const user = userEvent.setup()
    await renderApp('/servers')
    await screen.findByRole('heading', { level: 1, name: 'Servers' })
    await user.click(screen.getByTestId('page-help-button'))
    await screen.findByTestId('page-help')
    await user.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByTestId('page-help')).toBeNull())
    expect(localStorage.getItem(KEY)).toBe('closed')
    await waitFor(() => expect(screen.getByTestId('page-help-button')).toHaveFocus())
  })

  it('is remembered in this browser and stays open on the next page', async () => {
    localStorage.setItem(KEY, 'open')
    const { router } = await renderApp('/servers')
    const panel = await screen.findByTestId('page-help')
    expect(panel).toHaveAccessibleName('Help: Servers')
    await router.push('/tasks')
    await waitFor(() => expect(screen.getByTestId('page-help')).toHaveAccessibleName('Help: Tasks'))
  })

  it('shows the section of the open tab first', async () => {
    localStorage.setItem(KEY, 'open')
    await renderApp('/ledger?tab=witnesses')
    const current = await screen.findByTestId('help-current-tab')
    expect(within(current).getByRole('heading', { level: 3 })).toHaveTextContent(
      /This tab: Witnesses/,
    )
    // the page-level text follows it
    const panel = screen.getByTestId('page-help')
    const headings = within(panel)
      .getAllByRole('heading', { level: 3 })
      .map((h) => h.textContent)
    expect(headings[0]).toMatch(/^This tab:/)
    expect(headings).toContain('What this page is for')
  })

  it('has no Help button or panel on the sign-in page', async () => {
    await renderApp('/login', { user: null })
    await screen.findByRole('heading', { name: /sign in to kingresdb/i })
    expect(screen.queryByTestId('page-help-button')).toBeNull()
  })

  it('is a modal sheet on a narrow screen: it is not restored open, traps Tab and closes with Escape', async () => {
    narrowScreen()
    localStorage.setItem(KEY, 'open')
    const user = userEvent.setup()
    await renderApp('/servers')
    await screen.findByRole('heading', { level: 1, name: 'Servers' })
    expect(screen.queryByTestId('page-help')).toBeNull()
    await user.click(screen.getByTestId('page-help-button'))
    const sheet = await screen.findByRole('dialog', { name: 'Help: Servers' })
    expect(sheet).toHaveAttribute('aria-modal', 'true')
    await waitFor(() => expect(within(sheet).getByRole('heading', { level: 2 })).toHaveFocus())
    // Shift+Tab from the first control wraps to the last one inside the sheet
    await user.tab({ shift: true })
    expect(sheet.contains(document.activeElement)).toBe(true)
    await user.keyboard('{Escape}')
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Help: Servers' })).toBeNull())
    // what is kept for the wide screen is not changed by the sheet
    expect(localStorage.getItem(KEY)).toBe('open')
  })

  it('shows the text again after a round trip to another page (open, closed and narrow)', async () => {
    const user = userEvent.setup()
    const { router } = await renderApp('/servers')
    await screen.findByRole('heading', { level: 1, name: 'Servers' })
    await user.click(screen.getByTestId('page-help-button'))
    await screen.findByText('What this page is for')
    // away with the panel open, and back
    await router.push('/databases')
    await screen.findByRole('heading', { level: 1, name: 'Databases' })
    await screen.findByText('What this page is for')
    await router.push('/servers')
    await screen.findByText('What this page is for')
    // away with the panel closed, back, open it
    await user.keyboard('h')
    await waitFor(() => expect(screen.queryByTestId('page-help')).toBeNull())
    await router.push('/databases')
    await router.push('/servers')
    await screen.findByRole('heading', { level: 1, name: 'Servers' })
    await user.keyboard('h')
    expect(await screen.findByText('What this page is for')).toBeInTheDocument()
    expect(screen.queryByText('Loading the help…')).toBeNull()
  })

  it('narrow: the sheet closes on navigation and the text is there when it is opened again', async () => {
    narrowScreen()
    const user = userEvent.setup()
    const { router } = await renderApp('/servers')
    await screen.findByRole('heading', { level: 1, name: 'Servers' })
    await user.click(screen.getByTestId('page-help-button'))
    await screen.findByText('What this page is for')
    await router.push('/databases')
    await waitFor(() => expect(screen.queryByTestId('page-help')).toBeNull())
    await router.push('/servers')
    await screen.findByRole('heading', { level: 1, name: 'Servers' })
    await user.click(screen.getByTestId('page-help-button'))
    expect(await screen.findByText('What this page is for')).toBeInTheDocument()
  })

  it('narrow: Tab never leaves the sheet, even when focus fell to the page, and h closes it', async () => {
    narrowScreen()
    const user = userEvent.setup()
    await renderApp('/servers')
    await screen.findByRole('heading', { level: 1, name: 'Servers' })
    await user.click(screen.getByTestId('page-help-button'))
    const sheet = await screen.findByRole('dialog', { name: 'Help: Servers' })
    await screen.findByText('What this page is for')
    ;(document.activeElement as HTMLElement).blur()
    await user.tab()
    expect(sheet.contains(document.activeElement)).toBe(true)
    await user.keyboard('h')
    await waitFor(() => expect(screen.queryByRole('dialog', { name: 'Help: Servers' })).toBeNull())
    await waitFor(() => expect(screen.getByTestId('page-help-button')).toHaveFocus())
  })

  it('gives focus back to the Help button when the key h closes the panel from the page', async () => {
    const user = userEvent.setup()
    await renderApp('/servers')
    await screen.findByRole('heading', { level: 1, name: 'Servers' })
    await user.click(screen.getByTestId('page-help-button'))
    await screen.findByTestId('page-help')
    await user.keyboard('h')
    await waitFor(() => expect(screen.queryByTestId('page-help')).toBeNull())
    await waitFor(() => expect(screen.getByTestId('page-help-button')).toHaveFocus())
  })

  it('puts the Help button before the actions of the page head', async () => {
    await renderApp('/databases')
    await screen.findByRole('heading', { level: 1, name: 'Databases' })
    const button = screen.getByTestId('page-help-button')
    const siblings = Array.from(button.parentElement!.children)
    expect(siblings[0]).toBe(button)
    expect(siblings.length).toBeGreaterThan(1)
  })
})
