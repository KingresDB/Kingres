// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// Round-trip freshness: an action that waits for a step is offered the step, and once the step is done (on its own page, or in
// place) the action is available again when the person comes back, without a reload. The tests run with the cache settings of
// the real app (an answer stays fresh for a minute, a page that is left stays in the cache), because the test harness
// otherwise reads every answer again and would hide a step that forgot to refresh what the first page decided on.
import { afterEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { mockServer } from '@/mocks/server'
import { getState } from '@/mocks/http'
import { warmupOf } from '@/mocks/warmup'
import { renderApp, settled, hrefOf, type AppHarness } from './helpers'

afterEach(() => {
  mockServer.resetHandlers()
  localStorage.clear()
})

/** Renders the app, then gives its cache the lifetimes of the real app before the first page of the trip is opened. */
async function renderLikeProduction(path: string, user = 'admin'): Promise<AppHarness> {
  const app = await renderApp('/dashboard', { user })
  const options = app.queryClient.getDefaultOptions()
  app.queryClient.setDefaultOptions({
    ...options,
    queries: { ...options.queries, staleTime: 60_000, gcTime: 300_000 },
  })
  await app.router.push(path)
  return app
}

const isBlocked = (el: HTMLElement): boolean => el.getAttribute('aria-disabled') === 'true'

describe('Create database: sharding is off, so the checkbox waits for the setting', () => {
  it('turns on in Settings, and the checkbox is free when the person comes back', async () => {
    getState().settings.features.sharding = false
    const user = userEvent.setup()
    const { router } = await renderLikeProduction('/databases')
    await settled()
    await user.click(await screen.findByRole('button', { name: /^create database$/i }))
    const dialog = await screen.findByRole('dialog', { name: /create database/i })
    const checkbox = within(dialog).getByRole('checkbox', { name: /spread this database/i })
    expect(checkbox).toBeDisabled()
    const link = within(dialog).getAllByRole('link', { name: /cluster settings/i })[0]!
    expect(hrefOf(link)).toBe('/settings#settings-features')
    await user.click(link)
    await waitFor(() => expect(router.currentRoute.value.name).toBe('settings'))

    await user.click(await screen.findByRole('checkbox', { name: /sharding/i }))
    await user.click(screen.getByRole('button', { name: /save settings/i }))
    await user.click(
      await within(await screen.findByRole('dialog', { name: /turn on/i })).findByRole('button', {
        name: /^turn on permanently$/i,
      }),
    )
    await waitFor(() => expect(getState().settings.features.sharding).toBe(true))

    await user.click(await screen.findByTestId('return-link'))
    await waitFor(() => expect(router.currentRoute.value.fullPath).toBe('/databases'))
    await user.click(await screen.findByRole('button', { name: /^create database$/i }))
    const again = await screen.findByRole('dialog', { name: /create database/i })
    await waitFor(() =>
      expect(within(again).getByRole('checkbox', { name: /spread this database/i })).toBeEnabled(),
    )
  })
})

describe('Import database: data transfer is off, so the button waits for the setting', () => {
  it('turns on in Settings, and the button is enabled when the person comes back', async () => {
    getState().settings.dataTransfer = { ...getState().settings.dataTransfer!, enabled: false }
    const user = userEvent.setup()
    const { router } = await renderLikeProduction('/databases')
    await settled()
    expect(isBlocked(await screen.findByTestId('import-database'))).toBe(true)
    const link = within(await screen.findByTestId('import-remedy')).getByRole('link', {
      name: /turn it on in settings/i,
    })
    expect(hrefOf(link)).toBe('/settings#settings-data-transfer')
    await user.click(link)
    await waitFor(() => expect(router.currentRoute.value.name).toBe('settings'))

    await user.click(
      await screen.findByRole('checkbox', { name: /allow table export and import/i }),
    )
    await user.click(screen.getByRole('button', { name: /save settings/i }))
    await waitFor(() => expect(getState().settings.dataTransfer?.enabled).toBe(true))

    await user.click(await screen.findByTestId('return-link'))
    await waitFor(() => expect(router.currentRoute.value.fullPath).toBe('/databases'))
    await waitFor(() => expect(isBlocked(screen.getByTestId('import-database'))).toBe(false))
    expect(screen.queryByTestId('import-remedy')).toBeNull()
  })
})

describe('Create database: the replica count shown is the one the step set', () => {
  it('shows the new count after the replica count dialog of the Replication page', async () => {
    const user = userEvent.setup()
    const { router } = await renderLikeProduction('/databases')
    await settled()
    // the Databases page read the options of a new database (a minute is fresh)
    await waitFor(() => expect(getState().settings.defaultReplicaCount).toBe(1))
    await router.push('/replication')
    await user.click(await screen.findByRole('button', { name: /^change replica count$/i }))
    const dialog = await screen.findByRole('dialog', { name: /change the replica count/i })
    const count = within(dialog).getByLabelText(/standbys per shard group/i)
    await user.clear(count)
    await user.type(count, '2')
    await user.click(within(dialog).getByRole('button', { name: /^change replica count$/i }))
    await waitFor(() => expect(getState().settings.defaultReplicaCount).toBe(2))

    await router.push('/databases')
    await user.click(await screen.findByRole('button', { name: /^create database$/i }))
    const create = await screen.findByRole('dialog', { name: /create database/i })
    await waitFor(() => expect(within(create).getByTestId('replica-count')).toHaveTextContent('2'))
  })
})

describe('Mirrors: mirroring is off, and is turned on in place', () => {
  it('offers New mirror at once, with no reload', async () => {
    const user = userEvent.setup()
    getState().settings.cdc = { ...getState().settings.cdc!, enabled: false }
    await renderLikeProduction('/mirrors')
    await user.click(await screen.findByTestId('mirrors-turn-on'))
    await waitFor(() => expect(getState().settings.cdc?.enabled).toBe(true))
    expect(await screen.findByTestId('mirrors-setup')).toBeVisible()
    expect(screen.queryByTestId('mirrors-off')).toBeNull()
  })
})

describe('Database: the ledger is off, so the ledger of a table waits for it', () => {
  it('turns on in place and the table button is free at once', async () => {
    const user = userEvent.setup()
    await renderLikeProduction('/databases/reports')
    await settled()
    expect(isBlocked(await screen.findByTestId('ledger-monthly_totals'))).toBe(true)
    await user.click(within(await screen.findByTestId('ledger-off')).getByTestId('turn-on-ledger'))
    const dialog = await screen.findByRole('dialog', { name: /edit reports/i })
    await user.selectOptions(within(dialog).getByLabelText(/ledger mode/i), 'optIn')
    await user.click(within(dialog).getByRole('button', { name: /^save changes$/i }))
    await waitFor(() =>
      expect(getState().databases.find((d) => d.info.name === 'reports')?.info.ledger.mode).toBe(
        'optIn',
      ),
    )
    await waitFor(() => expect(screen.queryByTestId('ledger-off')).toBeNull())
    await waitFor(() => expect(isBlocked(screen.getByTestId('ledger-monthly_totals'))).toBe(false))
  })
})

describe('Warm-up: a part is off, and is turned on in place', () => {
  it('shows the tab at once, without the notice of the part that was off', async () => {
    const user = userEvent.setup()
    warmupOf(getState()).settings.enabled = true
    await renderLikeProduction('/warmup?tab=tables')
    await user.click(await screen.findByTestId('warmup-part-off-on'))
    await waitFor(() => expect(warmupOf(getState()).settings.keeper.enabled).toBe(true))
    await waitFor(() => expect(screen.queryByTestId('warmup-part-off')).toBeNull())
  })
})
