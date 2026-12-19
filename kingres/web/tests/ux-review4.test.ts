// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The fourth review of the console (the pages that were not read in depth before: Warm-up, Upgrade, Security): a list of the
// contract is read to its end and not to its first page, a field that was emptied is not sent as '', a choice that belongs to a
// version or a preview is dropped when the version or the options change, a typed value is not lost to a poll, and the
// operations and the facts of the contract that a page area is about are offered or shown.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { getState } from '@/mocks/http'
import { mockServer } from '@/mocks/server'
import { warmupOf } from '@/mocks/warmup'
import { upgradeOf } from '@/mocks/upgrade'
import { storedSecrets } from '@/mocks/storedsecrets'
import type { components } from '@/api/schema'
import { renderApp } from './helpers'

type S = components['schemas']
const API = '*/api/v1'

beforeEach(() => {
  // The mock state is rebuilt for each test by the setup file.
})

function switchOn(parts: string[]): void {
  const w = warmupOf(getState())
  w.settings.enabled = true
  for (const p of parts)
    (w.settings as unknown as Record<string, { enabled: boolean }>)[p]!.enabled = true
}

const OPTIONS = {
  enabled: true,
  indexes: true,
  toast: false,
  newestPartitions: null,
  priority: 100,
  targetPercent: 95,
  standbys: null,
}
const policy = (id: number, table: string): S['WarmPolicy'] =>
  ({
    id,
    database: 'shop',
    schema: 'public',
    table,
    options: OPTIONS,
    binding: {
      state: 'ok',
      boundOid: 1,
      boundSignature: 'x',
      nowOid: null,
      nowSignature: null,
      sameColumns: null,
      checkedAt: null,
    },
    state: 'warm',
    instances: [
      {
        serverId: '10.0.0.11',
        instanceId: 1,
        role: 'primary',
        state: 'warm',
        reason: null,
        relations: 1,
        expectedBytes: 1024,
        expectedExact: true,
        residentBytes: 1024,
        observedAt: null,
        stale: false,
        targetPercent: 95,
        lastPassAt: null,
        lastPassReason: null,
        nextPassNotBefore: null,
      },
    ],
    revision: 1,
    createdAt: '2026-12-01T00:00:00Z',
    createdBy: 'admin',
    updatedAt: '2026-12-01T00:00:00Z',
    updatedBy: 'admin',
  }) as unknown as S['WarmPolicy']
const warmDb = (database: string): S['WarmupDatabase'] => ({
  database,
  enabled: true,
  state: 'on',
  reason: null,
  installed: [],
  changedAt: '2026-12-01T00:00:00Z',
  changedBy: 'admin',
  taskId: null,
})
const run = (id: number): S['WarmupRun'] =>
  ({
    id,
    taskId: null,
    state: 'succeeded',
    paused: false,
    pauseReason: null,
    startedBy: 'admin',
    startedAt: '2026-12-01T00:00:00Z',
    finishedAt: '2026-12-01T00:01:00Z',
    totals: {
      relations: 1,
      blocksRead: 10,
      secondsReading: 1,
      chunks: 1,
      chunksLocked: 0,
      chunksTimeout: 0,
      secondsGaveWay: 0,
    },
    items: [],
    relations: null,
  }) as unknown as S['WarmupRun']

describe('Warm-up reads a list to its end', () => {
  it('the tables: the second page is read and listed, and the next pass tab lists it too', async () => {
    switchOn(['keeper'])
    const asked: (string | null)[] = []
    mockServer.use(
      http.get(`${API}/warmup/tables`, ({ request }) => {
        const cursor = new URL(request.url).searchParams.get('cursor')
        asked.push(cursor)
        return cursor
          ? HttpResponse.json({ items: [policy(2, 'invoices')], nextCursor: null })
          : HttpResponse.json({ items: [policy(1, 'orders')], nextCursor: 'page-2' })
      }),
    )
    const user = userEvent.setup()
    await renderApp('/warmup?tab=tables')
    expect(await screen.findByTestId('policy-1', {}, { timeout: 30_000 })).toBeInTheDocument()
    expect(await screen.findByTestId('policy-2')).toBeInTheDocument()
    expect(asked).toContain('page-2')
    expect(screen.queryByTestId('tables-more')).toBeNull()
    await user.click(screen.getByRole('tab', { name: 'Next pass' }))
    const table = await screen.findByTestId('nextpass-table')
    expect(within(table).getByText('shop.public.orders')).toBeInTheDocument()
    expect(within(table).getByText('shop.public.invoices')).toBeInTheDocument()
    expect(screen.queryByTestId('nextpass-more')).toBeNull()
  })

  it('the databases: a database of the second page has its switch', async () => {
    switchOn([])
    mockServer.use(
      http.get(`${API}/warmup/databases`, ({ request }) => {
        const cursor = new URL(request.url).searchParams.get('cursor')
        return cursor
          ? HttpResponse.json({ items: [warmDb('beta')], nextCursor: null })
          : HttpResponse.json({ items: [warmDb('alpha')], nextCursor: 'page-2' })
      }),
    )
    await renderApp('/warmup?tab=databases')
    expect(await screen.findByTestId('db-alpha', {}, { timeout: 30_000 })).toBeInTheDocument()
    expect(await screen.findByTestId('db-beta')).toBeInTheDocument()
  })

  it('the runs: a list that has older runs says so, and the run that is opened is the run that was clicked', async () => {
    switchOn(['manual'])
    mockServer.use(
      http.get(`${API}/warmup/runs`, () =>
        HttpResponse.json({ items: [run(2), run(1)], nextCursor: 'older' }),
      ),
      http.get(`${API}/warmup/runs/:id`, async ({ params }) => {
        await new Promise((r) => setTimeout(r, 80))
        return HttpResponse.json({
          ...run(Number(params.id)),
          items: [
            {
              serverId: '10.0.0.11',
              instanceId: 1,
              state: 'succeeded',
              relations: 1,
              blocksRead: 5,
              millis: 2,
              skippedLocked: 0,
              waitingReason: null,
              errorCode: null,
            },
          ],
        })
      }),
    )
    const user = userEvent.setup()
    await renderApp('/warmup?tab=runs')
    expect(await screen.findByTestId('runs-more', {}, { timeout: 30_000 })).toHaveTextContent(
      /older runs are not listed/,
    )
    const table = within(await screen.findByTestId('runs-table'))
    await user.click(table.getByRole('button', { name: '1' }))
    expect(await screen.findByRole('heading', { name: 'Run 1' })).toBeInTheDocument()
    await user.click(table.getByRole('button', { name: '2' }))
    // the heading of the run that was open before does not stay while the new one is read
    expect(screen.queryByRole('heading', { name: 'Run 1' })).toBeNull()
    expect(await screen.findByRole('heading', { name: 'Run 2' })).toBeInTheDocument()
  })
})

describe('Warm-up forms', () => {
  it('a warm table with the field "Newest partitions" emptied is saved with null (all), not with an empty string', async () => {
    switchOn(['keeper'])
    warmupOf(getState()).databases.push(warmDb('shop'))
    const user = userEvent.setup()
    await renderApp('/warmup?tab=tables')
    await user.click(await screen.findByTestId('add-table', {}, { timeout: 30_000 }))
    const d = within(await screen.findByRole('dialog', { name: /Add a table/ }))
    await user.type(d.getByTestId('wt-database'), 'shop')
    await user.type(d.getByTestId('wt-table'), 'orders')
    const newest = d.getByLabelText(/Newest partitions/)
    await user.type(newest, '5')
    await user.clear(newest)
    await user.click(d.getByTestId('wt-preview-btn'))
    await d.findByTestId('wt-preview')
    await user.click(d.getByTestId('wt-save'))
    await waitFor(() => expect(warmupOf(getState()).policies).toHaveLength(1))
    expect(warmupOf(getState()).policies[0]!.options.newestPartitions).toBeNull()
  })

  it('a preview is dropped when the options change, so a table cannot be saved on the figures of other options', async () => {
    switchOn(['keeper'])
    const user = userEvent.setup()
    await renderApp('/warmup?tab=tables')
    await user.click(await screen.findByTestId('add-table', {}, { timeout: 30_000 }))
    const d = within(await screen.findByRole('dialog', { name: /Add a table/ }))
    await user.type(d.getByTestId('wt-database'), 'shop')
    await user.type(d.getByTestId('wt-table'), 'orders')
    await user.click(d.getByTestId('wt-preview-btn'))
    await d.findByTestId('wt-preview')
    expect(d.getByTestId('wt-save')).toBeEnabled()
    await user.type(d.getByLabelText(/^Priority/), '5')
    await waitFor(() => expect(d.queryByTestId('wt-preview')).toBeNull())
    expect(d.getByTestId('wt-save')).toBeDisabled()
  })

  it('the pause of all warming waits for a whole number of minutes from 1 to 1440', async () => {
    switchOn([])
    const user = userEvent.setup()
    await renderApp('/warmup')
    const minutes = await screen.findByLabelText(/^Minutes/, {}, { timeout: 30_000 })
    const pause = screen.getByTestId('warmup-pause')
    expect(pause).not.toHaveAttribute('aria-disabled')
    await user.clear(minutes)
    expect(pause).toHaveAttribute('aria-disabled', 'true')
    await user.click(pause)
    expect(warmupOf(getState()).settings.pausedUntil ?? null).toBeNull()
    await user.type(minutes, '2000')
    expect(pause).toHaveAttribute('aria-disabled', 'true')
    await user.clear(minutes)
    await user.type(minutes, '15')
    expect(pause).not.toHaveAttribute('aria-disabled')
  })

  it('an emptied number of the settings is not a change', async () => {
    switchOn([])
    const user = userEvent.setup()
    await renderApp('/warmup?tab=settings')
    const field = await screen.findByLabelText(
      'limits.readLimitMegabytesPerSecond',
      {},
      { timeout: 30_000 },
    )
    const save = screen.getByTestId('settings-save')
    expect(save).toHaveAttribute('aria-disabled', 'true')
    await user.clear(field)
    expect(save).toHaveAttribute('aria-disabled', 'true')
    expect(save).toHaveTextContent('Save 0 change(s)')
    await user.type(field, '7')
    expect(save).not.toHaveAttribute('aria-disabled')
    expect(save).toHaveTextContent('Save 1 change(s)')
  })

  it('what is typed in the settings of a server stays while the list of servers is read again', async () => {
    switchOn([])
    const user = userEvent.setup()
    const harness = await renderApp('/warmup?tab=settings')
    const id = getState().servers[0]!.id
    const budget = await screen.findByLabelText(`budget of ${id}`, {}, { timeout: 30_000 })
    await user.type(budget, '25')
    expect(budget).toHaveValue(25)
    // the servers answer differently at the next poll (a lag, a state), which made the rows again and emptied the field
    getState().servers[0]!.hostname = 'renamed.example.internal'
    await harness.queryClient.invalidateQueries({ queryKey: ['servers'] })
    await new Promise((r) => setTimeout(r, 60))
    expect(screen.getByLabelText(`budget of ${id}`)).toHaveValue(25)
  })
})

describe('Upgrade', () => {
  it('the checks of one version are not the checks of another: a changed version needs the checks again', async () => {
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    await user.click(await screen.findByTestId('upgrade-check'))
    await waitFor(() => expect(screen.getByTestId('upgrade-version')).toHaveValue('0.3.0'))
    await user.click(screen.getByTestId('upgrade-preflight'))
    await screen.findByTestId('upgrade-checks')
    await user.click(screen.getByTestId('upgrade-backup'))
    const start = screen.getByTestId('upgrade-start')
    await waitFor(() => expect(start).not.toHaveAttribute('aria-disabled'))
    const field = screen.getByTestId('upgrade-version')
    await user.clear(field)
    await user.type(field, '0.3.1')
    expect(screen.queryByTestId('upgrade-checks')).toBeNull()
    expect(start).toHaveAttribute('aria-disabled', 'true')
    expect(screen.getByTestId('upgrade-start-reason')).toHaveTextContent(/Run the checks first/)
  })

  it('says when the last check ran, or that none has', async () => {
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    await waitFor(() =>
      expect(screen.getByTestId('upgrade-checked')).toHaveTextContent(/No check has run yet/),
    )
    await user.click(screen.getByTestId('upgrade-check'))
    await waitFor(() =>
      expect(screen.getByTestId('upgrade-checked')).toHaveTextContent(/Last checked .* UTC/),
    )
  })

  it('shows on which servers a release key is trusted', async () => {
    const id = getState().servers[0]!.id
    upgradeOf(getState()).keys[0]!.servers = [
      { serverId: id, state: 'trusted' },
      { serverId: 'other.example', state: 'absent' },
    ]
    await renderApp('/settings/upgrade')
    const cell = await screen.findByTestId(`upgrade-key-servers-${'a'.repeat(8)}`)
    expect(cell).toHaveTextContent(`${id}: trusted`)
    expect(cell).toHaveTextContent('other.example: absent')
  })

  it('says that a run past the first extension update cannot be undone by a cancel', async () => {
    const user = userEvent.setup()
    const harness = await renderApp('/settings/upgrade')
    await user.click(await screen.findByTestId('upgrade-check'))
    await waitFor(() => expect(screen.getByTestId('upgrade-version')).toHaveValue('0.3.0'))
    await user.click(screen.getByTestId('upgrade-preflight'))
    await screen.findByTestId('upgrade-checks')
    await user.click(screen.getByTestId('upgrade-backup'))
    await waitFor(() =>
      expect(screen.getByTestId('upgrade-start')).not.toHaveAttribute('aria-disabled'),
    )
    await user.click(screen.getByTestId('upgrade-start'))
    const dialog = await screen.findByRole('dialog')
    await user.type(within(dialog).getByRole('textbox'), '0.3.0')
    await user.click(within(dialog).getByRole('button', { name: /start the upgrade/i }))
    await within(dialog).findByText(/finished|preflight/i)
    expect(screen.queryByTestId('upgrade-point-of-no-return')).toBeNull()
    upgradeOf(getState()).pointOfNoReturn = true
    await harness.queryClient.invalidateQueries({ queryKey: ['upgrade'] })
    expect(await screen.findByTestId('upgrade-point-of-no-return')).toHaveTextContent(
      /first extension update/,
    )
  })
})

describe('Security: the root key of a server', () => {
  const seed = (): string => {
    const id = getState().servers[0]!.id
    storedSecrets(getState()).push({
      secretId: 's-1f2e3d',
      kind: 'backup.s3',
      audience: 'all',
      owner: { kind: 'backupRepository', id: 'main' },
      activeGeneration: 1,
      stagedGeneration: 0,
      version: 'ab'.repeat(16),
      updatedAt: '2026-12-06T08:00:00Z',
      updatedBy: 'alice',
      servers: [{ serverId: id, state: 'ok', activeGeneration: 1, stagedGeneration: 0 }],
    })
    return id
  }

  it('an administrator moves the secrets of a server to a new root key (a task secret.rekey)', async () => {
    const id = seed()
    const user = userEvent.setup()
    await renderApp('/security?tab=secrets')
    await user.click(await screen.findByTestId(`rekey-${id}`))
    const dialog = within(await screen.findByRole('dialog', { name: /new root key/i }))
    expect(dialog.getByText(/sealed again under a new root key/)).toBeInTheDocument()
    await user.click(dialog.getByRole('button', { name: /make the new key/i }))
    await waitFor(() =>
      expect(getState().tasks.some((t) => t.task.kind === 'secret.rekey')).toBe(true),
    )
    expect(getState().tasks.find((t) => t.task.kind === 'secret.rekey')!.task.subject?.id).toBe(id)
  })

  it('a role below administrator sees the button blocked, with the role that takes the step', async () => {
    const id = seed()
    await renderApp('/security?tab=secrets', { user: 'ops' })
    const button = await screen.findByTestId(`rekey-${id}`)
    expect(button).toHaveAttribute('aria-disabled', 'true')
    expect(within(button).getByTestId('gate-reason')).toHaveTextContent(/kingres_admin/)
  })
})

describe('the words of a warm table whose table was replaced', () => {
  it('do not send the person to an "adopt" that the console has no button for', async () => {
    switchOn(['keeper'])
    const p = policy(1, 'orders')
    p.binding = { ...p.binding, state: 'tableChanged', nowOid: 2 }
    warmupOf(getState()).policies.push(p)
    const user = userEvent.setup()
    await renderApp('/warmup?tab=tables')
    await user.click(
      await screen.findByRole('button', { name: 'shop.public.orders' }, { timeout: 30_000 }),
    )
    const note = await screen.findByText(/The table was replaced/)
    expect(note).toHaveTextContent(/Remove the policy and add the table again/)
    expect(note).not.toHaveTextContent(/Adopt it/)
  })
})
