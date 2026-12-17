// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The prerequisites of the data pages (databases, tables, workbench, ledger, clone and snapshots): where an action waits for a step
// that comes first, the page says so in words and offers the step right there, only to a role that can take it; a lower role is told
// which role can. The refusals with a problem code of the area carry the same step.
import { describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { endpoints } from '@/api/endpoints'
import { getState } from '@/mocks/http'
import { mockServer } from '@/mocks/server'
import { remedyFor } from '@/lib/remedies'
import { renderApp, settled, hrefOf } from './helpers'

const API = '*/api/v1'

function lockSharding(): void {
  mockServer.use(
    http.get(`${API}/databases/:name/features`, () =>
      HttpResponse.json({
        features: [
          {
            feature: 'sharding',
            state: 'locked',
            lockedBy: 'fixture_lock',
            lockReason: 'Locks out distributed tables.',
          },
        ],
      }),
    ),
  )
}

describe('the remedies of the data area, by problem code', () => {
  it('has a step for each prerequisite code of the area, run by the role that the contract names', () => {
    expect(remedyFor('signing_key_missing')).toMatchObject({
      to: { name: 'ledger', query: { tab: 'signing' } },
      op: 'createLedgerSigningKey',
    })
    expect(remedyFor('ledger_not_published')).toMatchObject({
      to: { name: 'ledger', query: { tab: 'publication' } },
      op: 'updateLedgerSettings',
    })
    expect(remedyFor('ledger_witness_policy_invalid')?.to).toMatchObject({
      query: { tab: 'witnesses' },
    })
    expect(remedyFor('clone_snapshot_disabled')?.op).toBe('updateCloneSnapshotSettings')
    expect(remedyFor('data_transfer_disabled')?.op).toBe('updateClusterSettings')
  })
})

describe('Databases', () => {
  it('shows why Import is blocked, with the way to the setting, and tells a role that cannot', async () => {
    getState().settings.dataTransfer = { ...getState().settings.dataTransfer!, enabled: false }
    await renderApp('/databases')
    await settled()
    const note = await screen.findByTestId('import-remedy')
    expect(note).toHaveTextContent(/data transfer is turned off/i)
    expect(hrefOf(within(note).getByRole('link', { name: /turn it on in settings/i }))).toBe(
      '/settings#settings-data-transfer',
    )
  })

  it('offers to create the first database from the empty state, to an administrator', async () => {
    getState().databases.splice(0, getState().databases.length)
    const user = userEvent.setup()
    await renderApp('/databases')
    await settled()
    await user.click(await screen.findByTestId('empty-create-database'))
    expect(await screen.findByRole('dialog', { name: /create database/i })).toBeInTheDocument()
  })

  it('does not let a read-only role act on the empty state, and says why', async () => {
    getState().databases.splice(0, getState().databases.length)
    await renderApp('/databases', { user: 'viewer' })
    await settled()
    expect(await screen.findByTestId('empty-create-database')).toHaveAttribute(
      'aria-disabled',
      'true',
    )
  })
})

describe('Database page', () => {
  it('turns on sharding in place: a button that opens the settings, for an administrator', async () => {
    const user = userEvent.setup()
    await renderApp('/databases/reports')
    await settled()
    const box = await screen.findByTestId('sharding-off')
    expect(box).toHaveTextContent(/tables cannot be distributed/i)
    await user.click(within(box).getByTestId('turn-on-sharding'))
    expect(await screen.findByRole('dialog', { name: /edit/i })).toBeInTheDocument()
  })

  it('shows a role below the administrator the button blocked, never active', async () => {
    await renderApp('/databases/reports', { user: 'ops' })
    await settled()
    expect(await screen.findByTestId('turn-on-sharding')).toHaveAttribute('aria-disabled', 'true')
    expect(screen.getByTestId('tables-open-settings')).toHaveAttribute('aria-disabled', 'true')
  })

  it('says under the tables, in words, that the ledger is off and offers the settings', async () => {
    const user = userEvent.setup()
    await renderApp('/databases/reports')
    await settled()
    const line = await screen.findByTestId('tables-prereq')
    expect(line).toHaveTextContent(/ledger is off, so a table cannot get a ledger/i)
    await user.click(within(line).getByTestId('tables-open-settings'))
    expect(await screen.findByRole('dialog', { name: /edit/i })).toBeInTheDocument()
  })

  it('offers the ledger switch on the Ledger card of a database whose ledger is off', async () => {
    const user = userEvent.setup()
    await renderApp('/databases/reports')
    await settled()
    const box = await screen.findByTestId('ledger-off')
    await user.click(within(box).getByTestId('turn-on-ledger'))
    expect(await screen.findByRole('dialog', { name: /edit/i })).toBeInTheDocument()
  })

  it('blocks Enable ledger of a table while the database has no ledger, with the reason read by a screen reader', async () => {
    await renderApp('/databases/reports')
    await settled()
    const button = await screen.findByTestId('ledger-monthly_totals')
    expect(button).toHaveAttribute('aria-disabled', 'true')
    expect(button).toHaveTextContent(/turn on the ledger for this database first/i)
  })

  it('does not offer the sharding or ledger switch on a database that is not managed: it points to the adoption', async () => {
    getState().databases.find((d) => d.info.name === 'reports')!.info.managed = false
    await renderApp('/databases/reports')
    await settled()
    const note = await screen.findByTestId('db-not-managed')
    expect(
      within(note).getByRole('link', { name: /adopt it from the databases page/i }),
    ).toBeVisible()
    expect(screen.getByTestId('turn-on-sharding')).toHaveAttribute('aria-disabled', 'true')
  })

  it('tells a role that cannot adopt which role can', async () => {
    getState().databases.find((d) => d.info.name === 'reports')!.info.managed = false
    await renderApp('/databases/reports', { user: 'ops' })
    await settled()
    const note = await screen.findByTestId('db-not-managed')
    expect(within(note).queryByRole('link', { name: /adopt/i })).toBeNull()
    expect(within(note).getByTestId('remedy-role')).toHaveTextContent(/kingres_admin/)
  })

  it('names the extension that locks an action and links to the extensions of the database', async () => {
    lockSharding()
    await renderApp('/databases/shop')
    await settled()
    const note = await screen.findByTestId('remedy')
    expect(note).toHaveTextContent(/locked by fixture_lock/i)
    expect(hrefOf(within(note).getByRole('link', { name: /review the extensions/i }))).toBe(
      '/databases/shop?tab=extensions',
    )
  })

  it('opens the query workbench for this database from the empty list of tables', async () => {
    getState()
      .databases.find((d) => d.info.name === 'shop')!
      .tables.splice(0)
    await renderApp('/databases/shop')
    await settled()
    const links = await screen.findAllByRole('link', { name: /open the query workbench/i })
    expect(links.map((l) => hrefOf(l))).toContain('/workbench?db=shop')
  })

  it('links the closure banner to the task and to the reopening on the Clone tab', async () => {
    getState().closedDatabases = ['shop']
    await renderApp('/databases/shop')
    await settled()
    const banner = await screen.findByTestId('closure-banner')
    expect(hrefOf(within(banner).getByRole('link', { name: /see the task/i }))).toBe('/tasks')
    expect(hrefOf(await screen.findByRole('link', { name: /reopen it on the clone tab/i }))).toBe(
      '/databases/shop?tab=clone',
    )
  })

  it('tells a role below the administrator who can turn clone on, instead of a link to a form it cannot save', async () => {
    await renderApp('/databases/shop?tab=clone', { user: 'ops' })
    const off = await screen.findByTestId('clone-off')
    expect(within(off).queryByRole('link')).toBeNull()
    expect(within(off).getByTestId('clone-settings-role')).toHaveTextContent(/kingres_admin/)
  })

  it('keeps the link to the clone settings for an administrator', async () => {
    await renderApp('/databases/shop?tab=clone')
    const off = await screen.findByTestId('clone-off')
    expect(hrefOf(within(off).getByRole('link', { name: /clone and snapshots/i }))).toBe(
      '/settings#settings-clone-snapshot',
    )
  })
})

describe('Table page', () => {
  it('turns on sharding where the table is, and opens the settings of the database', async () => {
    const user = userEvent.setup()
    await renderApp('/databases/reports/tables/public/monthly_totals')
    await settled()
    const box = await screen.findByTestId('table-sharding-off')
    expect(box).toHaveTextContent(/this table cannot be distributed/i)
    await user.click(within(box).getByTestId('table-turn-on-sharding'))
    expect(await screen.findByRole('dialog', { name: /edit/i })).toBeInTheDocument()
  })

  it('does not show the sharding step on a table of a database that has sharding', async () => {
    await renderApp('/databases/shop/tables/public/notes')
    await settled()
    await screen.findByTestId('table-facts')
    expect(screen.queryByTestId('table-sharding-off')).toBeNull()
  })

  it('names the extension that locks the actions and links to the extensions tab', async () => {
    lockSharding()
    await renderApp('/databases/shop/tables/public/notes')
    await settled()
    const link = await screen.findByRole('link', {
      name: /review the extensions of this database/i,
    })
    expect(hrefOf(link)).toBe('/databases/shop?tab=extensions')
  })

  it('says a change holds the table and links to the tasks', async () => {
    mockServer.use(
      http.get(`${API}/databases/shop/schemas/public/tables/notes`, () =>
        HttpResponse.json({
          schema: 'public',
          name: 'notes',
          classes: ['plain'],
          distribution: null,
          ledger: null,
          homeShardGroupId: 0,
          estimatedRows: 1,
          sizeBytes: 1,
          columns: [],
          operation: {
            kind: 'table.distribute',
            role: 'subject',
            taskId: 7,
            source: 'task',
            step: null,
          },
        }),
      ),
    )
    await renderApp('/databases/shop/tables/public/notes')
    await settled()
    const note = await screen.findByTestId('table-held')
    expect(note).toHaveTextContent(/is running \(task 7\)/i)
    expect(hrefOf(within(note).getByRole('link', { name: /see the task/i }))).toBe('/tasks')
  })
})

describe('Workbench', () => {
  it('starts on the database that the link names', async () => {
    await renderApp('/workbench?db=reports')
    await screen.findByRole('option', { name: 'reports' })
    await waitFor(() =>
      expect((screen.getByLabelText('Database') as HTMLSelectElement).value).toBe('reports'),
    )
  })

  it('says that the list of databases could not be read, instead of an empty list', async () => {
    mockServer.use(
      http.get(`${API}/databases`, () =>
        HttpResponse.json(
          { type: 'about:blank', title: 'Down', status: 503, code: 'service_unavailable' },
          { status: 503 },
        ),
      ),
    )
    await renderApp('/workbench')
    expect(await screen.findByRole('alert')).toBeInTheDocument()
  })

  it('offers to create the first database when there is none', async () => {
    getState().databases.splice(0, getState().databases.length)
    await renderApp('/workbench')
    const box = await screen.findByTestId('no-database')
    expect(hrefOf(within(box).getByRole('link', { name: /create a database/i }))).toBe(
      '/databases?new=1',
    )
  })

  it('tells a role that cannot create a database which role can', async () => {
    getState().databases.splice(0, getState().databases.length)
    await renderApp('/workbench', { user: 'ops' })
    const box = await screen.findByTestId('no-database')
    expect(within(box).queryByRole('link')).toBeNull()
    expect(within(box).getByTestId('remedy-role')).toHaveTextContent(/kingres_admin/)
  })
})

describe('Ledger', () => {
  it('offers the databases from the empty state, to a role that can turn a ledger on', async () => {
    getState().databases.forEach((d) => {
      d.info.ledger = { mode: 'off', digestIntervalSeconds: 3600 }
    })
    await renderApp('/ledger')
    await settled()
    expect(
      hrefOf(
        await screen.findByRole('link', { name: /open the databases and turn on the ledger/i }),
      ),
    ).toBe('/databases')
  })

  it('says on the Anchoring tab, next to Anchor now, that no target is on, and offers the first target', async () => {
    const user = userEvent.setup()
    mockServer.use(http.get(`${API}/ledger/anchor-targets`, () => HttpResponse.json({ items: [] })))
    await renderApp('/ledger?tab=anchoring&db=shop')
    const note = await screen.findByTestId('anchor-no-target')
    expect(note).toHaveTextContent(/no anchor target is turned on/i)
    await user.click(within(note).getByTestId('anchor-add-target'))
    expect(await screen.findByRole('dialog')).toBeInTheDocument()
  })

  it('names the steps that aggregate checkpoints wait for, on the Digests tab', async () => {
    mockServer.use(
      http.get(`${API}/databases/:name/ledger/aggregates`, () =>
        HttpResponse.json({ items: [], nextCursor: null }),
      ),
    )
    await renderApp('/ledger?tab=digests&db=shop')
    expect(hrefOf(await screen.findByRole('link', { name: /turn the publication on/i }))).toBe(
      '/ledger?db=shop&tab=publication',
    )
    expect(hrefOf(screen.getByRole('link', { name: /create a signing key/i }))).toBe(
      '/ledger?db=shop&tab=signing',
    )
  })
})

describe('Atomic visibility', () => {
  it('says in words why the stage cannot change while a task of the database runs, with the link to the tasks', async () => {
    const harness = await renderApp('/databases/shop/atomic-visibility')
    await settled()
    await screen.findByTestId('av-state')
    const current = await endpoints.getAtomicVisibility('shop')
    mockServer.use(
      http.get(`${API}/databases/shop/atomic-visibility`, () =>
        HttpResponse.json({ ...current, taskId: 9 }),
      ),
    )
    await harness.queryClient.invalidateQueries()
    const note = await screen.findByTestId('av-blocked')
    expect(note).toHaveTextContent(/cannot be changed now/i)
    expect(hrefOf(within(note).getByRole('link', { name: /see the task/i }))).toBe('/tasks')
  })
})
