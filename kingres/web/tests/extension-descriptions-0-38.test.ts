// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The descriptions of the extensions and the conflicts between them (contract 0.38.0): the catalogue and the Extensions tab of a database show
// the description collapsed under the summary, a warning line that names the other extension, and, when the other extension is installed in the
// same database, the warning in full before the switch. A database whose sharding is off says that extensions need sharding, with a button that
// opens its edit dialog.
import { beforeEach, describe, expect, it } from 'vitest'
import { createPinia } from 'pinia'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { axe } from 'vitest-axe'
import { endpoints } from '@/api/endpoints'
import { installedNames, splitConflicts } from '@/lib/extensions'
import type { DatabaseExtensionCatalogueEntry } from '@/api/types'
import { ok } from './schema-check'
import { renderApp, signInAs } from './helpers'

const row = async (name: string) =>
  within(await screen.findByTestId(`ext-${name}`, {}, { timeout: 30_000 }))
const dbTab = (db: string) => `/databases/${db}?tab=extensions`

describe('the helpers of the conflicts', () => {
  const lines = [
    { name: 'a', text: 'ta' },
    { name: 'b', text: 'tb' },
  ]
  it('splits the conflicts by the extensions that are installed in the database', () => {
    expect(splitConflicts(lines, new Set(['b']))).toEqual({
      installed: [{ name: 'b', text: 'tb' }],
      others: [{ name: 'a', text: 'ta' }],
    })
    expect(splitConflicts(lines, new Set())).toEqual({ installed: [], others: lines })
    expect(splitConflicts([], new Set(['a']))).toEqual({ installed: [], others: [] })
  })
  it('knows the installed names of a catalogue', () => {
    const items = [
      { name: 'x', installed: true },
      { name: 'y', installed: false },
    ] as DatabaseExtensionCatalogueEntry[]
    expect([...installedNames(items)]).toEqual(['x'])
  })
})

describe('the mock carries the fields of the contract', () => {
  beforeEach(async () => {
    await signInAs(createPinia())
  })
  it('the catalogue, the entry and the catalogue of a database have a description and the conflicts', async () => {
    const cat = await endpoints.listExtensionCatalog()
    ok(cat, 'ExtensionCatalog')
    for (const e of cat.items) {
      expect(e.description.length, e.name).toBeGreaterThan(20)
      expect(Array.isArray(e.extensionConflicts), e.name).toBe(true)
    }
    const citus = await endpoints.getExtensionCatalogEntry('citus')
    expect(citus.extensionConflicts.map((c) => c.name)).toEqual(['timescaledb'])
    const db = await endpoints.getDatabaseExtensionCatalogue('shop')
    ok(db, 'DatabaseExtensionCatalogue')
    const types = db.items.find((e) => e.name === 'fixture_types')
    expect(types?.description).toContain('fixture')
    expect(types?.extensionConflicts.map((c) => c.name)).toEqual(['fixture_index'])
  })
})

describe('the catalogue of the cluster', () => {
  it('shows the description collapsed under the summary and opens it with the button', async () => {
    await renderApp('/settings/extensions')
    const reg = within(await screen.findByTestId('registry-table', {}, { timeout: 30_000 }))
    const toggle = reg.getByTestId('about-toggle-plpgsql')
    const body = reg.getByTestId('about-plpgsql')
    expect(toggle).toHaveAttribute('aria-expanded', 'false')
    expect(toggle).toHaveAttribute('aria-controls', body.id)
    expect(body).not.toBeVisible()
    await userEvent.setup().click(toggle)
    expect(toggle).toHaveAttribute('aria-expanded', 'true')
    expect(body).toBeVisible()
    expect(body).toHaveTextContent('PL/pgSQL procedural language')
    await userEvent.setup().click(toggle)
    expect(body).not.toBeVisible()
  })

  it('names the other extension in a warning line, on both sides, even for a refused entry', async () => {
    await renderApp('/settings/extensions')
    const reg = within(await screen.findByTestId('registry-table', {}, { timeout: 30_000 }))
    const citus = within(reg.getByTestId('reg-citus'))
    expect(citus.getByTestId('conflicts-citus')).toHaveTextContent('Conflicts with timescaledb.')
    expect(citus.getByTestId('conflicts-citus')).toHaveTextContent('first library')
    expect(
      within(reg.getByTestId('reg-timescaledb')).getByTestId('conflicts-timescaledb'),
    ).toHaveTextContent('Conflicts with citus.')
    expect(reg.queryByTestId('conflicts-plpgsql')).toBeNull()
  })

  it('searches the description too', async () => {
    await renderApp('/settings/extensions')
    await screen.findByTestId('registry-table', {}, { timeout: 30_000 })
    await userEvent.setup().type(screen.getByLabelText('Search'), 'hypertables')
    const reg = within(screen.getByTestId('registry-table'))
    expect(reg.getByTestId('reg-timescaledb')).toBeInTheDocument()
    expect(reg.queryByTestId('reg-plpgsql')).toBeNull()
  })
})

describe('the Extensions tab of a database', () => {
  it('shows the description collapsed and the conflict with an extension that is not installed as a line', async () => {
    await renderApp(dbTab('shop'))
    const r = await row('citus')
    expect(r.getByTestId('about-citus')).not.toBeVisible()
    expect(r.getByTestId('conflicts-citus')).toHaveTextContent('Conflicts with timescaledb.')
    expect(r.queryByTestId('installed-conflicts-citus')).toBeNull()
  })

  it('shows the conflict with an extension that is installed in the same database in full, before the switch', async () => {
    await renderApp(dbTab('shop'))
    // fixture_index is installed in shop; fixture_types conflicts with it.
    const r = await row('fixture_types')
    const warning = r.getByTestId('installed-conflicts-fixture_types')
    expect(warning).toHaveTextContent(
      'Conflicts with fixture_index, which is installed in this database.',
    )
    expect(warning).toHaveTextContent('only one of them should be used')
    const sw = r.getByRole('switch')
    // The warning comes before the switch in the reading order, and the switch is not disabled by it.
    expect(warning.compareDocumentPosition(sw) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(sw.getAttribute('aria-disabled')).not.toBe('true')
    // It is not drawn twice: the line under the summary is for the extensions that are not installed here.
    expect(r.queryByTestId('conflicts-fixture_types')).toBeNull()
  })

  it('the same pair seen from the other database: the installed side changes', async () => {
    await renderApp(dbTab('reports'))
    // fixture_types is installed in reports; fixture_index conflicts with it.
    const r = await row('fixture_index')
    expect(r.getByTestId('installed-conflicts-fixture_index')).toHaveTextContent(
      'Conflicts with fixture_types, which is installed in this database.',
    )
    const own = await row('fixture_types')
    expect(own.getByTestId('conflicts-fixture_types')).toHaveTextContent(
      'Conflicts with fixture_index.',
    )
    expect(own.queryByTestId('installed-conflicts-fixture_types')).toBeNull()
  })

  it('has no accessibility violation with the description open and the warnings shown', async () => {
    const { container } = await renderApp(dbTab('shop'))
    const r = await row('fixture_types')
    await userEvent.setup().click(r.getByTestId('about-toggle-fixture_types'))
    expect(r.getByTestId('about-fixture_types')).toBeVisible()
    expect(await axe(container)).toHaveNoViolations()
  })
})

describe('a database whose sharding is off', () => {
  it('says that extensions need sharding and opens the edit dialog of the database', async () => {
    // reports has sharding off in the mock.
    await renderApp(dbTab('reports'))
    const notice = await screen.findByTestId('sharding-off', {}, { timeout: 30_000 })
    expect(notice).toHaveTextContent('Extensions need sharding on in this database')
    expect(notice).toHaveTextContent('Turn sharding on to add one')
    expect(screen.queryByRole('dialog')).toBeNull()
    await userEvent.setup().click(within(notice).getByRole('button', { name: 'Edit the database' }))
    const dlg = await screen.findByRole('dialog', { name: /Edit reports/ })
    expect(within(dlg).getByLabelText(/sharding/i)).toBeInTheDocument()
  })

  it('shows no notice where sharding is on', async () => {
    await renderApp(dbTab('shop'))
    await row('plpgsql')
    expect(screen.queryByTestId('sharding-off')).toBeNull()
  })

  it('has no accessibility violation with the notice', async () => {
    const { container } = await renderApp(dbTab('reports'))
    await screen.findByTestId('sharding-off', {}, { timeout: 30_000 })
    await waitFor(async () => expect(await axe(container)).toHaveNoViolations())
  })
})
