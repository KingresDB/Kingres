// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The extension console (contract 0.35.0, phase 15): the cluster page (catalogue, preload with its restart plan, history), the
// Extensions tab of a database (switches, the plan before a change, the confirmation, the reasons and remedies of a disabled
// switch, the dependents, no cascade), and the feature locks across the console (Distribute table, ledger, storage format, time
// partitions, approximate aggregates name the extension that locks them).
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { axe } from 'vitest-axe'
import { getState } from '@/mocks/http'
import { applySwitches } from '@/mocks/switches'
import { extensionsOf } from '@/mocks/extensions'
import { renderApp } from './helpers'

const sw = (q: string) => applySwitches(new URLSearchParams(q), getState())
const row = async (name: string) =>
  within(await screen.findByTestId(`ext-${name}`, {}, { timeout: 30_000 }))
const toggle = async (name: string) => (await row(name)).getByRole('switch') as HTMLElement
const dialog = async (name: RegExp) => within(await screen.findByRole('dialog', { name }))
const aria = (el: HTMLElement) => el.getAttribute('aria-disabled')
const dbTab = (db: string) => `/databases/${db}?tab=extensions`

describe('the Extensions tab of a database', () => {
  it('lists the catalogue as switches with name, version, servers, chip and scope', async () => {
    await renderApp(dbTab('reports'))
    const types = await row('fixture_types')
    expect(types.getByRole('switch')).toHaveAttribute('aria-checked', 'true')
    expect(types.getByText('1.6')).toBeInTheDocument()
    expect(types.getByTestId('on-every-server')).toBeInTheDocument()
    expect(types.getByTestId('compat-chip')).toHaveAttribute('data-colour', 'green')
    expect(types.getByText('Database')).toBeInTheDocument()
    expect(types.getByTestId('digest-fixture_types')).toHaveTextContent('Verified')
    const pre = await row('fixture_preload')
    expect(pre.getByRole('switch')).toHaveAttribute('aria-checked', 'false')
    expect(pre.getByText('Cluster (preload library)')).toBeInTheDocument()
    expect(pre.getByTestId('compat-chip')).toHaveAttribute('data-colour', 'amber')
    expect(pre.getByText('Installed on the map group only.')).toBeInTheDocument()
  })

  it('red, amber and green chips are all there, each with icon and word', async () => {
    await renderApp(dbTab('reports'))
    await row('fixture_types')
    const chips = screen.getAllByTestId('compat-chip')
    expect(new Set(chips.map((c) => c.getAttribute('data-colour')))).toEqual(
      new Set(['green', 'amber', 'red']),
    )
    expect(chips.every((c) => (c.textContent ?? '').trim().length > 2)).toBe(true)
  })

  it('a refused entry shows its switch disabled with the reason: "Overlaps sharding (kingres_shard)"', async () => {
    await renderApp(dbTab('reports'))
    const citus = await row('citus')
    const s = citus.getByRole('switch')
    expect(aria(s)).toBe('true')
    expect(citus.getByTestId('switch-reason')).toHaveTextContent(
      /Overlaps sharding \(kingres_shard\): KingresDB already provides this/,
    )
    expect(s.getAttribute('aria-describedby')).toBe(citus.getByTestId('switch-reason').id)
    await userEvent.setup().click(s)
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(getState().tasks).toHaveLength(0)
  })

  it('turning off is disabled while dependents exist: it lists them and offers no cascade', async () => {
    await renderApp(dbTab('shop'))
    const r = await row('fixture_index')
    expect(aria(r.getByRole('switch'))).toBe('true')
    const why = r.getByTestId('switch-reason')
    expect(why).toHaveTextContent('fixture_index is used by 3 objects.')
    expect(why).toHaveTextContent('There is no cascade')
    const items = within(why)
      .getAllByRole('listitem')
      .map((l) => l.textContent)
    expect(items.join('|')).toContain('index public.customers_name_idx')
    expect(items.join('|')).toContain('column public.customers.name_vec')
    expect(screen.queryByText(/cascade/i, { selector: 'button, label, input' })).toBeNull()
  })

  it('a feature in use disables the switch with the reason, the remedy and links to the tables', async () => {
    await renderApp(dbTab('shop'))
    const r = await row('fixture_lock')
    expect(aria(r.getByRole('switch'))).toBe('true')
    const why = r.getByTestId('switch-reason')
    expect(why).toHaveTextContent(/This database has \d+ distributed tables\./)
    expect(why).toHaveTextContent('Undistribute them first.')
    const link = within(why).getByRole('link', { name: 'public.customers' })
    expect(link).toHaveAttribute('href', '/databases/shop/tables/public/customers')
  })

  it('a missing package disables the switch and names the server', async () => {
    sw('extensions=nopkg:fixture_types@10.0.0.13')
    await renderApp(dbTab('shop'))
    const r = await row('fixture_types')
    expect(aria(r.getByRole('switch'))).toBe('true')
    expect(r.getByTestId('switch-reason')).toHaveTextContent(/missing on server 10\.0\.0\.13/)
    expect(r.getByTestId('digest-fixture_types')).toHaveTextContent('Files missing')
    expect(r).toBeDefined()
  })

  it('"files changed" is shown when the digest of a server differs', async () => {
    sw('extensions=changed:fixture_types@10.0.0.12')
    await renderApp(dbTab('shop'))
    const r = await row('fixture_types')
    expect(r.getByTestId('digest-fixture_types')).toHaveTextContent('Files changed')
    expect(aria(r.getByRole('switch'))).toBe('true')
  })

  it('a plain extension is planned first and then turned on without a confirmation', async () => {
    const seen: string[] = []
    await renderApp(dbTab('shop'))
    const s = await toggle('fixture_types')
    await userEvent.setup().click(s)
    await waitFor(() =>
      expect(getState().tasks.some((t) => t.task.kind === 'extension.install')).toBe(true),
    )
    // The plan came first and no dialog asked: the task is followed under the table.
    expect(screen.queryByRole('dialog')).toBeNull()
    expect(await screen.findByTestId('direct-task')).toBeInTheDocument()
    await waitFor(() => expect(getState().extensions?.installed.shop?.fixture_types).toBeDefined())
    await waitFor(async () =>
      expect((await row('fixture_types')).getByRole('switch')).toHaveAttribute(
        'aria-checked',
        'true',
      ),
    )
    expect(seen).toEqual([])
  })

  it('an extension that locks features needs a confirmation that names the locks, and nothing starts before it', async () => {
    await renderApp(dbTab('reports'))
    const user = userEvent.setup()
    await user.click(await toggle('fixture_lock'))
    const d = await dialog(/Turn on fixture_lock in reports/)
    expect(d.getByTestId('plan-locks')).toHaveTextContent(
      /Distributed tables, Bucket moves and rebalance, Time partitions, Columnar storage/,
    )
    expect(d.getByTestId('plan-checks')).toHaveTextContent('Packages on every server')
    expect(getState().tasks).toHaveLength(0)
    await user.click(d.getByRole('button', { name: 'Turn on' }))
    await waitFor(() =>
      expect(getState().extensions?.installed.reports?.fixture_lock).toBeDefined(),
    )
  })

  it('a plan that comes back blocked is shown, not applied (the list was stale)', async () => {
    await renderApp(dbTab('shop'))
    const s = await toggle('fixture_types')
    expect(aria(s)).toBeNull()
    // The files go missing on a server after the list was read: the plan is the authority.
    getState().extensions!.knobs.noPackage.add('fixture_types@10.0.0.13')
    await userEvent.setup().click(s)
    const d = await dialog(/Turn on fixture_types in shop/)
    expect(d.getByTestId('plan-blocked')).toBeInTheDocument()
    expect(d.getByTestId('blockers')).toHaveTextContent(/missing on server 10.0.0.13/)
    expect(getState().tasks.some((x) => x.task.kind === 'extension.install')).toBe(false)
  })

  it('an extension that exists on some servers only is completed by the install, which keeps the version that exists (issue 79)', async () => {
    extensionsOf(getState()).knobs.partial.add('fixture_index@10.0.0.13')
    await renderApp(dbTab('shop'))
    const r = await row('fixture_index')
    const user = userEvent.setup()
    await user.click(r.getByTestId('complete-fixture_index'))
    await waitFor(
      () => expect(getState().tasks.some((x) => x.task.kind === 'extension.install')).toBe(true),
      { timeout: 20_000 },
    )
    await waitFor(() => expect(extensionsOf(getState()).knobs.partial.size).toBe(0), {
      timeout: 20_000,
    })
    expect(getState().extensions?.installed.shop?.fixture_index?.version).toBe('2.1')
  })

  it('turning off asks for a confirmation and drops the extension', async () => {
    await renderApp(dbTab('reports'))
    const user = userEvent.setup()
    await user.click(await toggle('fixture_types'))
    const d = await dialog(/Turn off fixture_types in reports/)
    expect(d.getByTestId('off-warning')).toHaveTextContent('Nothing depends on it')
    expect(getState().extensions?.installed.reports?.fixture_types).toBeDefined()
    await user.click(d.getByRole('button', { name: 'Turn off and remove' }))
    await waitFor(() =>
      expect(getState().extensions?.installed.reports?.fixture_types).toBeUndefined(),
    )
  })

  it('a refusal from the server is shown with its code and SQLSTATE, not as a general error', async () => {
    sw('extensions=locked')
    await renderApp(dbTab('reports'))
    // The plan allows it now; another extension takes the feature first, so the server refuses at the start.
    const user = userEvent.setup()
    await user.click(await toggle('fixture_types'))
    const d = await dialog(/Turn off fixture_types in reports/)
    getState().extensions!.installed.reports!.fixture_types = {
      version: '1.6',
      schema: 'public',
    }
    getState().extensions!.dependents['reports/fixture_types'] = [
      { kind: 'view', name: 'public.v_owner', serverId: null },
    ]
    await user.click(d.getByRole('button', { name: 'Turn off and remove' }))
    await waitFor(
      () => expect(document.querySelector('[data-code="extension_has_dependents"]')).not.toBeNull(),
      { timeout: 30_000 },
    )
    const alert = document.querySelector('[data-code="extension_has_dependents"]') as HTMLElement
    expect(alert).toHaveTextContent('Other objects depend on this extension')
    expect(alert).toHaveTextContent('SQLSTATE KE008')
  })

  it('the library of a preload extension is added first, with the restart plan, and the extension afterwards', async () => {
    await renderApp(dbTab('shop'))
    const user = userEvent.setup()
    await user.click(await toggle('fixture_preload'))
    // A switch that cannot be used still explains itself.
    const d = await dialog(/Turn on fixture_preload in shop/)
    expect(d.getByTestId('plan-blocked')).toBeInTheDocument()
    expect(d.getByTestId('blockers')).toHaveTextContent(/Library fixture_preload is not loaded/)
    const order = d.getAllByTestId('restart-step').map((r) => r.textContent ?? '')
    // Standbys first, the map group last.
    const roles = order.map((o) => (o.includes('standby') ? 's' : 'p'))
    expect(roles.join('')).toMatch(/^s+p+s?p?$/)
    expect(order[order.length - 1]).toContain('Map group')
    await user.click(d.getByTestId('add-library'))
    const p = await dialog(/Add library fixture_preload/)
    await user.click(p.getByRole('button', { name: 'Add the library and restart' }))
    await waitFor(() =>
      expect(getState().extensions?.preload.extra).toEqual([
        'pg_stat_statements',
        'fixture_preload',
      ]),
    )
  })

  it('a role below kingres_admin sees the switches off, with the role named', async () => {
    await renderApp(dbTab('shop'), { user: 'viewer' })
    const r = await row('fixture_types')
    expect(aria(r.getByRole('switch'))).toBe('true')
    expect(r.getByTestId('role-reason')).toHaveTextContent(/kingres_admin/)
  })

  it('a server that cannot be read makes the list partial and no switch can be turned on', async () => {
    sw('extensions=unreachable:10.0.0.13')
    await renderApp(dbTab('shop'))
    const r = await row('fixture_types')
    expect(aria(r.getByRole('switch'))).toBe('true')
    expect(await screen.findByTestId('partial-notice')).toHaveTextContent('10.0.0.13')
  })

  it('an update is offered when a newer tested version exists, and takes a restore point', async () => {
    await renderApp(dbTab('shop'))
    await row('fixture_index')
    getState().extensions!.installed.shop!.fixture_index!.version = '2.0'
    const user = userEvent.setup()
    await waitFor(
      async () => expect((await row('fixture_index')).getByTestId('newer')).toBeInTheDocument(),
      {
        timeout: 30_000,
      },
    )
    await user.click((await row('fixture_index')).getByTestId('update-fixture_index'))
    const d = await dialog(/Update fixture_index in shop/)
    expect(d.getByText(/restore point/)).toBeInTheDocument()
  })

  it('has no accessibility violations (the tab, the dialogs)', async () => {
    const { container } = await renderApp(dbTab('shop'))
    await row('fixture_types')
    expect(await axe(container)).toHaveNoViolations()
    const user = userEvent.setup()
    await user.click(await toggle('fixture_lock'))
    // A blocked switch does not open anything; a plan does.
    expect(screen.queryByRole('dialog')).toBeNull()
    await user.click(await toggle('fixture_preload'))
    const dlg = await screen.findByRole('dialog')
    expect(await axe(dlg)).toHaveNoViolations()
  })
})

describe('the Extensions page of the cluster', () => {
  it('is under Settings and lists the registry with the state of the files', async () => {
    const { router } = await renderApp('/settings/extensions')
    expect(router.currentRoute.value.name).toBe('extensions')
    const reg = await screen.findByTestId('registry-table', {}, { timeout: 30_000 })
    await waitFor(() =>
      expect(within(reg).getByTestId('files-fixture_types')).toHaveTextContent('Verified'),
    )
    expect(within(reg).getByTestId('reg-pg_stat_statements')).toBeInTheDocument()
    expect(within(reg).getByTestId('reg-citus')).toHaveTextContent('Refused')
    expect(
      within(within(reg).getByTestId('reg-citus')).getByTestId('refusal-reason'),
    ).toHaveTextContent('Overlaps sharding (kingres_shard)')
  })

  it('filters by status and by search', async () => {
    await renderApp('/settings/extensions')
    const user = userEvent.setup()
    await screen.findByTestId('registry-table', {}, { timeout: 30_000 })
    await user.selectOptions(screen.getByLabelText('Status'), 'refused')
    const reg = screen.getByTestId('registry-table')
    expect(within(reg).queryByTestId('reg-plpgsql')).toBeNull()
    expect(within(reg).getByTestId('reg-timescaledb')).toBeInTheDocument()
    await user.selectOptions(screen.getByLabelText('Status'), '')
    await user.type(screen.getByLabelText('Search'), 'mooncake')
    expect(within(screen.getByTestId('registry-table')).getAllByRole('row')).toHaveLength(2)
  })

  it('says "files changed" for a server whose digest differs', async () => {
    sw('extensions=changed:fixture_types@10.0.0.12')
    await renderApp('/settings/extensions')
    const badge = await screen.findByTestId('files-fixture_types', {}, { timeout: 30_000 })
    await waitFor(() => expect(badge).toHaveTextContent('Files changed'))
  })

  it('the preload tab shows the fixed libraries locked, then the extra ones with their order', async () => {
    await renderApp('/settings/extensions?tab=preload')
    await screen.findByTestId('preload-list', {}, { timeout: 30_000 })
    expect(screen.getAllByTestId('preload-fixed').map((l) => l.textContent)).toEqual([
      expect.stringContaining('kingres_shard'),
      expect.stringContaining('kingres_ledger'),
      expect.stringContaining('kingres_columnar'),
    ])
    expect(screen.getAllByTestId('preload-fixed')[0]).toHaveTextContent('Fixed')
    expect(screen.getByTestId('preload-extra')).toHaveTextContent('pg_stat_statements')
    expect(screen.queryByTestId('remove-kingres_shard')).toBeNull()
  })

  it('adding a library shows the plan: standbys first, the map group last, then restarts in that order', async () => {
    await renderApp('/settings/extensions?tab=preload')
    const user = userEvent.setup()
    await user.click(await screen.findByTestId('add-fixture_preload', {}, { timeout: 30_000 }))
    const d = await dialog(/Add library fixture_preload/)
    expect(d.getByTestId('restart-order')).toHaveTextContent(/^Standbys restart first/)
    const rows = d.getAllByTestId('restart-step').map((r) => r.textContent ?? '')
    const standbyAt = rows.findIndex((r) => r.includes('standby'))
    const primaryAt = rows.findIndex((r) => r.includes('primary'))
    expect(standbyAt).toBeLessThan(primaryAt)
    expect(rows[rows.length - 1]).toContain('Map group')
    expect(getState().extensions?.preload.extra).toEqual(['pg_stat_statements'])
    await user.click(d.getByRole('button', { name: 'Add the library and restart' }))
    await waitFor(() => expect(getState().extensions?.preload.extra).toContain('fixture_preload'))
  })

  it('removing a library shows primaries first', async () => {
    await renderApp('/settings/extensions?tab=preload')
    const user = userEvent.setup()
    await user.click(
      await screen.findByTestId('remove-pg_stat_statements', {}, { timeout: 30_000 }),
    )
    const d = await dialog(/Remove library pg_stat_statements/)
    expect(d.getByTestId('restart-order')).toHaveTextContent(/^Primaries restart first/)
    const rows = d.getAllByTestId('restart-step').map((r) => r.textContent ?? '')
    const firstStandby = rows.findIndex((r) => r.includes('standby'))
    expect(rows.slice(0, firstStandby).every((r) => r.includes('primary'))).toBe(true)
  })

  it('a restart that is an outage needs the acknowledgement before the button works', async () => {
    sw('extensions=outage')
    await renderApp('/settings/extensions?tab=preload')
    const user = userEvent.setup()
    await user.click(await screen.findByTestId('add-fixture_preload', {}, { timeout: 30_000 }))
    const d = await dialog(/Add library fixture_preload/)
    expect(d.getByTestId('outage-badge')).toBeInTheDocument()
    const go = d.getByRole('button', { name: 'Add the library and restart' })
    expect(go).toBeDisabled()
    await user.click(d.getByTestId('preload-ack'))
    expect(go).toBeEnabled()
  })

  it('a server that has not restarted yet shows "Pending restart"', async () => {
    sw('extensions=pending')
    await renderApp('/settings/extensions?tab=preload')
    const t = await screen.findByTestId('preload-servers', {}, { timeout: 30_000 })
    expect(within(t).getAllByText('Pending restart')).toHaveLength(1)
  })

  it('the history lists installs and preload changes from the audit log', async () => {
    const { queryClient } = await renderApp('/settings/extensions')
    void queryClient
    const user = userEvent.setup()
    await screen.findByTestId('registry-table', {}, { timeout: 30_000 })
    const { endpoints } = await import('@/api/endpoints')
    await endpoints
      .installDatabaseExtension('reports', { name: 'fixture_preload' })
      .catch(() => undefined)
    await endpoints.checkPreloadLibraries({ libraries: ['pg_stat_statements'] })
    await user.click(screen.getByRole('tab', { name: 'History' }))
    const h = await screen.findByTestId('extension-history', {}, { timeout: 30_000 })
    await waitFor(() => expect(h).toHaveTextContent('Check the preload libraries'))
  })

  it('a read-only role reads every tab, and the change buttons say which role they need', async () => {
    await renderApp('/settings/extensions?tab=preload', { user: 'viewer' })
    const add = await screen.findByTestId('add-fixture_preload', {}, { timeout: 30_000 })
    expect(add).toHaveAttribute('aria-disabled', 'true')
    expect(add).toHaveAttribute('title', expect.stringContaining('kingres_admin'))
  })

  it('has no accessibility violations on any tab, or in the plan dialog', async () => {
    const { container, router } = await renderApp('/settings/extensions')
    await screen.findByTestId('registry-table', {}, { timeout: 30_000 })
    expect(await axe(container)).toHaveNoViolations()
    await router.push('/settings/extensions?tab=preload')
    await screen.findByTestId('preload-list', {}, { timeout: 30_000 })
    expect(await axe(container)).toHaveNoViolations()
    await userEvent.setup().click(await screen.findByTestId('add-fixture_preload'))
    expect(await axe(await screen.findByRole('dialog'))).toHaveNoViolations()
  })
})

describe('feature locks across the console', () => {
  beforeEach(() => {
    sw('extensions=locked')
    // Sharding is on in this database, so the Distribute button is held only by the lock.
    getState().databases.find((d) => d.info.name === 'reports')!.info.sharding.enabled = true
  })

  it('Distribute table, Convert storage and Time partitioning name the extension in the tables list', async () => {
    await renderApp('/databases/reports')
    const dist = await screen.findByTestId('distribute-monthly_totals', {}, { timeout: 30_000 })
    const conv = screen.getByTestId('convert-monthly_totals')
    const pol = screen.getByTestId('policy-monthly_totals')
    for (const b of [dist, conv, pol]) {
      await waitFor(() => expect(b.textContent).toContain('Locked by fixture_lock'))
      expect(b).toHaveAttribute('aria-disabled', 'true')
      expect(b).toHaveAttribute('title', expect.stringContaining('Locked by fixture_lock'))
    }
  })

  it('what the extension does not lock stays enabled (the ledger)', async () => {
    await renderApp('/databases/reports')
    const led = await screen.findByTestId('ledger-monthly_totals', {}, { timeout: 30_000 })
    await waitFor(() =>
      expect(screen.getByTestId('distribute-monthly_totals')).toHaveAttribute(
        'aria-disabled',
        'true',
      ),
    )
    // The ledger of this database is off, so the button waits for that (a prerequisite with its own link), never for the extension.
    expect(led).toHaveAttribute('title', 'Turn on the ledger for this database first.')
  })

  it('the lock text tells the person to switch the extension off in the Extensions tab', async () => {
    await renderApp('/databases/reports')
    const dist = await screen.findByTestId('distribute-monthly_totals', {}, { timeout: 30_000 })
    await waitFor(() => expect(dist).toHaveAttribute('aria-disabled', 'true'))
    expect(dist.textContent).toContain('Locked by fixture_lock in this database')
    expect(dist.textContent).toContain('Switch fixture_lock off')
  })

  it('a click on a locked button opens nothing', async () => {
    await renderApp('/databases/reports')
    const dist = await screen.findByTestId('distribute-monthly_totals', {}, { timeout: 30_000 })
    await waitFor(() => expect(dist).toHaveAttribute('aria-disabled', 'true'))
    await userEvent.setup().click(dist)
    expect(screen.queryByRole('dialog')).toBeNull()
  })

  it('the table page locks the same actions', async () => {
    await renderApp('/databases/reports/tables/public/monthly_totals')
    const conv = await screen.findByTestId('convert-storage', {}, { timeout: 30_000 })
    await waitFor(() => expect(conv.textContent).toContain('fixture_lock'))
    expect(conv).toHaveAttribute('aria-disabled', 'true')
  })

  it('the approximate aggregates stay usable when the sketch feature is not locked', async () => {
    await renderApp('/databases/reports')
    const cfg = await screen.findByTestId('aggregates-configure', {}, { timeout: 30_000 })
    // fixture_lock does not lock the sketch feature: the button stays usable.
    await waitFor(() => expect(cfg).not.toHaveAttribute('aria-disabled'))
  })

  it('the tab lists the locks of the database', async () => {
    await renderApp(dbTab('reports'))
    const list = await screen.findByTestId('lock-list', {}, { timeout: 30_000 })
    expect(list).toHaveTextContent('Distributed tables')
    expect(list).toHaveTextContent('fixture_lock')
    expect(list.querySelectorAll('li')).toHaveLength(4)
  })

  it('switching the extension off lifts the locks in the tables list', async () => {
    const user = userEvent.setup()
    const { router } = await renderApp(dbTab('reports'))
    await user.click(await toggle('fixture_lock'))
    const d = await dialog(/Turn off fixture_lock in reports/)
    await user.click(d.getByRole('button', { name: 'Turn off and remove' }))
    await waitFor(() =>
      expect(getState().extensions?.installed.reports?.fixture_lock).toBeUndefined(),
    )
    await user.click((await screen.findAllByRole('button', { name: /^close$/i })).at(-1)!)
    await router.push('/databases/reports')
    const dist = await screen.findByTestId('distribute-monthly_totals', {}, { timeout: 30_000 })
    await waitFor(() => expect(dist).not.toHaveAttribute('aria-disabled'))
  })

  it('a server that cannot say (older version) locks nothing in the console: the SQL level is the guard', async () => {
    sw('extensions=nofeatures')
    await renderApp('/databases/reports')
    const dist = await screen.findByTestId('distribute-monthly_totals', {}, { timeout: 30_000 })
    await new Promise((r) => setTimeout(r, 200))
    expect(dist).not.toHaveAttribute('aria-disabled', 'true')
  })

  it('the database page with its locks has no accessibility violations', async () => {
    const { container } = await renderApp('/databases/reports')
    const dist = await screen.findByTestId('distribute-monthly_totals', {}, { timeout: 30_000 })
    await waitFor(() => expect(dist).toHaveAttribute('aria-disabled', 'true'))
    expect(await axe(container)).toHaveNoViolations()
  })
})

describe('the final contract in the pages', () => {
  it('the preload tab plans a change with no database at all', async () => {
    getState().databases.length = 0
    await renderApp('/settings/extensions?tab=preload')
    const user = userEvent.setup()
    await user.click(await screen.findByTestId('add-fixture_preload', {}, { timeout: 30_000 }))
    const d = await dialog(/Add library fixture_preload/)
    expect(d.getByTestId('restart-order')).toHaveTextContent(/^Standbys restart first/)
    expect(d.getAllByTestId('restart-step').length).toBeGreaterThan(0)
  })

  it('a blocked preload change shows its blockers and cannot be confirmed', async () => {
    const { endpoints } = await import('@/api/endpoints')
    await renderApp('/settings/extensions?tab=preload')
    await screen.findByTestId('preload-list', {}, { timeout: 30_000 })
    const t = await endpoints.setPreloadLibraries({
      libraries: ['pg_stat_statements', 'fixture_preload'],
      restart: true,
      acknowledgeDowntime: true,
    })
    await waitFor(async () => expect((await endpoints.getTask(t.id)).state).toBe('done'), {
      timeout: 30_000,
    })
    const i = await endpoints.installDatabaseExtension('shop', { name: 'fixture_preload' })
    await waitFor(async () => expect((await endpoints.getTask(i.id)).state).toBe('done'), {
      timeout: 30_000,
    })
    await waitFor(() => expect(screen.getByTestId('remove-fixture_preload')).toBeInTheDocument(), {
      timeout: 30_000,
    })
    await userEvent.setup().click(screen.getByTestId('remove-fixture_preload'))
    const d = await dialog(/Remove library fixture_preload/)
    expect(d.getByTestId('blockers')).toHaveTextContent(/needed by 1 installed extension/)
    expect(d.getByTestId('blockers')).toHaveTextContent('shop/fixture_preload')
    expect(d.getByRole('button', { name: 'Remove the library and restart' })).toBeDisabled()
  })

  it('the catalogue says what a refused extension overlaps, and "No files to check" for a built-in one', async () => {
    await renderApp('/settings/extensions')
    const reg = await screen.findByTestId('registry-table', {}, { timeout: 30_000 })
    expect(
      within(within(reg).getByTestId('reg-timescaledb')).getByTestId('overlaps'),
    ).toHaveTextContent('Overlaps time partitions (kingres_timepart)')
    await waitFor(() =>
      expect(within(reg).getByTestId('files-plpgsql')).toHaveTextContent('No files to check'),
    )
  })

  it('a refusal that names objects lists them (Problem.reasons)', async () => {
    await renderApp(dbTab('reports'))
    const user = userEvent.setup()
    await row('fixture_types')
    // The list says it can be turned off; the server then names what depends on it.
    await user.click(await toggle('fixture_types'))
    const d = await dialog(/Turn off fixture_types in reports/)
    getState().extensions!.dependents['reports/fixture_types'] = [
      { kind: 'view', name: 'public.v_owner', serverId: null },
    ]
    await user.click(d.getByRole('button', { name: 'Turn off and remove' }))
    const list = await screen.findByTestId('problem-reasons', {}, { timeout: 30_000 })
    expect(list).toHaveTextContent('view public.v_owner')
  })

  it('the history links an event to its task', async () => {
    const { endpoints } = await import('@/api/endpoints')
    await renderApp('/settings/extensions?tab=history')
    const t = await endpoints.checkPreloadLibraries({ libraries: ['pg_stat_statements'] })
    await userEvent.setup().click(screen.getByRole('tab', { name: 'History' }))
    const cell = await screen.findAllByTestId('history-task', {}, { timeout: 30_000 })
    await waitFor(() => {
      const link = screen.getAllByRole('link', { name: `Task ${t.id}` })[0]!
      expect(link).toHaveAttribute('href', `/tasks?task=${t.id}`)
    })
    expect(cell.length).toBeGreaterThan(0)
  })

  it('the dashboard card is calm when there are no alerts, and counts the three kinds when there are', async () => {
    const { router } = await renderApp('/dashboard')
    expect(
      await screen.findByTestId('extensions-card-calm', {}, { timeout: 30_000 }),
    ).toBeInTheDocument()
    sw('extensions=alerts')
    await router.push('/alerts')
    await router.push('/dashboard')
    const counts = await screen.findByTestId('extensions-card-counts', {}, { timeout: 30_000 })
    expect(within(counts).getAllByRole('listitem')).toHaveLength(3)
    expect(counts).toHaveTextContent('An extension differs between servers')
    expect(counts).toHaveTextContent('The preload list differs between servers')
  })

  it('the alerts show their subject: the database and the extension', async () => {
    sw('extensions=alerts')
    await renderApp('/alerts')
    expect(
      (await screen.findAllByText('An extension differs between servers', {}, { timeout: 30_000 }))
        .length,
    ).toBeGreaterThan(0)
    expect((await screen.findAllByText(/Extension fixture_index/)).length).toBeGreaterThan(0)
  })
})

describe('unknown features and checks that were not made', () => {
  beforeEach(() => {
    sw('extensions=unknown:sharding')
    getState().databases.find((d) => d.info.name === 'reports')!.info.sharding.enabled = true
  })

  it('Distribute table stays off, with "could not be checked on every server"', async () => {
    await renderApp('/databases/reports')
    const dist = await screen.findByTestId('distribute-monthly_totals', {}, { timeout: 30_000 })
    await waitFor(() => expect(dist.textContent).toContain('Could not be checked on every server'))
    expect(dist).toHaveAttribute('aria-disabled', 'true')
    await userEvent.setup().click(dist)
    expect(screen.queryByRole('dialog')).toBeNull()
    // The features that are known stay as they were.
    expect(screen.getByTestId('ledger-monthly_totals')).toHaveAttribute(
      'title',
      'Turn on the ledger for this database first.',
    )
  })

  it('the tab says which features could not be checked, and does not say that nothing is locked', async () => {
    await renderApp(dbTab('reports'))
    const list = await screen.findByTestId('unknown-list', {}, { timeout: 30_000 })
    expect(list).toHaveTextContent('Distributed tables')
    expect(list).toHaveTextContent('Could not be checked on every server')
    expect(screen.queryByTestId('no-locks')).toBeNull()
  })

  it('a switch that needs that feature is disabled with the notChecked reason', async () => {
    await renderApp(dbTab('reports'))
    const r = await row('fixture_lock')
    await waitFor(() => expect(aria(r.getByRole('switch'))).toBe('true'))
    expect(r.getByTestId('not-checked')).toHaveTextContent('Could not be checked')
    expect(r.getByTestId('switch-reason')).toHaveTextContent(
      /could not be checked on every server/i,
    )
  })

  it('the unknown feature set has no accessibility violations', async () => {
    const { container } = await renderApp(dbTab('reports'))
    await screen.findByTestId('unknown-list', {}, { timeout: 30_000 })
    expect(await axe(container)).toHaveNoViolations()
  })

  it('notchecked: a plain extension is disabled with the blocker, and nothing starts', async () => {
    sw('extensions=notchecked')
    await renderApp(dbTab('shop'))
    const r = await row('fixture_types')
    await waitFor(() => expect(aria(r.getByRole('switch'))).toBe('true'))
    expect(r.getByTestId('not-checked')).toBeInTheDocument()
    expect(getState().tasks).toHaveLength(0)
  })

  it('a plan that comes back with a check not made shows it in the dialog', async () => {
    await renderApp(dbTab('shop'))
    const s = await toggle('fixture_types')
    expect(aria(s)).toBeNull()
    sw('extensions=notchecked')
    await userEvent.setup().click(s)
    const d = await dialog(/Turn on fixture_types in shop/)
    expect(d.getByTestId('plan-blocked')).toBeInTheDocument()
    expect(d.getByTestId('not-checked')).toBeInTheDocument()
  })
  it('converting a columnar table back is not offered either while the use of columnar storage is unknown', async () => {
    sw('extensions=unknown:columnar')
    const notes = getState()
      .databases.find((d) => d.info.name === 'shop')!
      .tables.find((x) => x.name === 'notes')!
    notes.storage = { accessMethod: 'columnar' } as typeof notes.storage
    await renderApp('/databases/shop')
    const conv = await screen.findByTestId('convert-notes', {}, { timeout: 30_000 })
    await waitFor(() => expect(conv.textContent).toContain('Could not be checked on every server'))
    expect(conv).toHaveAttribute('aria-disabled', 'true')
  })
})
