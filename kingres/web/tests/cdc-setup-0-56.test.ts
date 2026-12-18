// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The guided set-up of a mirror (contract 0.55.0, phase 25): the source is saved and tested, the tables are named, the choices are made
// (with the truncate default "block"), the preflight report is read with its blockers and acknowledgements, and the mirror starts only with
// the digest of the report that was read and every acknowledgement given.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { cdcOf, cdcPlant, seedMirror } from '@/mocks/cdc'
import { mockServer } from '@/mocks/server'
import { readPreflight } from '@/lib/cdc'
import { renderApp } from './helpers'

const bodies: { path: string; body: Record<string, unknown> }[] = []
mockServer.events.on('request:start', async ({ request }) => {
  const path = new URL(request.url).pathname
  if (request.method === 'POST' && path.includes('/cdc/'))
    bodies.push({
      path,
      body: (await request
        .clone()
        .json()
        .catch(() => ({}))) as Record<string, unknown>,
    })
})
beforeEach(() => {
  bodies.length = 0
  cdcPlant.blocker = null
})

async function toStep(
  user: ReturnType<typeof userEvent.setup>,
  kind: 'postgres' | 'sqlserver' | 'db2',
) {
  const s = getState()
  s.settings.cdc!.enabled = true
  // a source that the person saved before
  seedMirror(s, { kind, state: 'draft' })
  cdcOf(s).mirrors.length = 0
  await renderApp('/mirrors')
  await user.click(await screen.findByTestId('mirrors-setup'))
  const setup = within(await screen.findByTestId('mirror-setup'))
  await user.selectOptions(setup.getByTestId('ms-source-select'), '1')
  await user.click(setup.getByTestId('ms-test'))
  expect(await setup.findByTestId('ms-test-result')).toHaveTextContent(/test result: ok/i)
  await user.click(setup.getByTestId('ms-next-1'))
  await user.type(setup.getByTestId('ms-name'), 'shop-mirror')
  await user.type(setup.getByTestId('ms-target'), 'reports')
  await user.type(setup.getByTestId('ms-schema-0'), 'public')
  await user.type(setup.getByTestId('ms-table-0'), 'orders')
  return setup
}

describe('the guided set-up of a mirror', () => {
  it('goes from the source to a running mirror: test, tables, choices, report, start', async () => {
    const user = userEvent.setup()
    const setup = await toStep(user, 'postgres')
    await user.click(setup.getByTestId('ms-next-2'))
    // the truncate default is block, with the sentence of the design
    expect(setup.getByTestId('ms-trunc-block')).toBeChecked()
    expect(
      setup.getByText(/routine reload of a source table .* pauses the mirror every time/i),
    ).toBeInTheDocument()
    expect(setup.getByText(/choose "apply" for a source that reloads tables/i)).toBeInTheDocument()
    await user.click(setup.getByTestId('ms-create'))
    expect(await setup.findByTestId('ms-nothing-blocks')).toBeInTheDocument()
    const created = bodies.find((b) => b.path.endsWith('/cdc/mirrors'))!
    expect(created.body).toMatchObject({
      name: 'shop-mirror',
      databaseName: 'reports',
      onTruncate: 'block',
      onBlockedTable: 'pause',
      snapshotMode: 'auto',
      tables: [{ sourceSchema: 'public', sourceTable: 'orders', kind: 'local' }],
    })
    // the report asks for an acknowledgement; the start waits for it
    const ack = setup.getByTestId('ms-ack-snapshot_locks:postgres')
    await user.click(setup.getByTestId('ms-next-4'))
    const start = await setup.findByTestId('ms-start')
    expect(start).toHaveAttribute('aria-disabled', 'true')
    await user.click(setup.getByRole('button', { name: /back/i }))
    await user.click(await setup.findByTestId('ms-ack-snapshot_locks:postgres'))
    expect(ack).toBeDefined()
    await user.click(setup.getByTestId('ms-next-4'))
    await user.click(await setup.findByTestId('ms-start'))
    expect(await setup.findByTestId('ms-started')).toBeInTheDocument()
    const startBody = bodies.find((b) => b.path.endsWith('/start'))!.body as {
      preflightDigest: string
      acknowledge: string[]
    }
    expect(startBody.acknowledge).toEqual(['snapshot_locks:postgres'])
    expect(startBody.preflightDigest).toMatch(/^pf-/)
    await waitFor(() => expect(cdcOf(getState()).mirrors[0]?.m.state).toBe('streaming'))
  })

  it('shows a blocker with the statements for the administrator of the source and does not go on', async () => {
    cdcPlant.blocker = 'wal_level_not_logical'
    const user = userEvent.setup()
    const setup = await toStep(user, 'postgres')
    await user.click(setup.getByTestId('ms-next-2'))
    await user.click(setup.getByTestId('ms-create'))
    const blockers = within(await setup.findByTestId('ms-blockers'))
    expect(blockers.getByText(/wal_level_not_logical/)).toBeInTheDocument()
    expect(blockers.getByText(/ALTER SYSTEM SET wal_level/)).toBeInTheDocument()
    expect(screen.getByText(/the product never runs them/i)).toBeInTheDocument()
    expect(setup.getByTestId('ms-next-4')).toHaveAttribute('aria-disabled', 'true')
  })

  it('creates a missing target database over the guide, which keeps its answers and takes the new database', async () => {
    const user = userEvent.setup()
    const setup = await toStep(user, 'postgres')
    await user.clear(setup.getByTestId('ms-target'))
    await user.type(setup.getByTestId('ms-target'), 'mirrored')
    await user.click(setup.getByTestId('ms-next-2'))
    await user.click(await setup.findByTestId('ms-create-database-open'))
    const dialog = await screen.findByRole('dialog', { name: /create database/i })
    expect(within(dialog).getByLabelText(/^name/i)).toHaveValue('mirrored')
    await user.click(within(dialog).getByRole('button', { name: /^create database$/i }))
    await waitFor(
      () => expect(screen.queryByRole('dialog', { name: /create database/i })).toBeNull(),
      {
        timeout: 20_000,
      },
    )
    // still the guide, at the same step, with every answer
    expect(screen.getByTestId('mirror-setup')).toBeInTheDocument()
    expect(setup.getByTestId('ms-target')).toHaveValue('mirrored')
    expect(setup.getByTestId('ms-table-0')).toHaveValue('orders')
    await waitFor(() => expect(setup.queryByTestId('ms-create-database')).toBeNull())
  })

  it('asks for the acknowledgement truncate_not_seen for a connector that reports no truncates', async () => {
    const user = userEvent.setup()
    const setup = await toStep(user, 'sqlserver')
    await user.click(setup.getByTestId('ms-next-2'))
    await user.click(setup.getByTestId('ms-create'))
    expect(await setup.findByTestId('ms-ack-truncate_not_seen')).toBeInTheDocument()
  })

  it('asks a Db2 mirror for its heartbeat table, shows the statements, sends it in the options and needs the acknowledgement', async () => {
    const user = userEvent.setup()
    const setup = await toStep(user, 'db2')
    await user.click(setup.getByTestId('ms-next-2'))
    // no table named: the console says what a Db2 mirror without one cannot do
    expect(setup.getByTestId('ms-hb-none')).toHaveTextContent(
      /newest transaction .* not delivered/i,
    )
    await user.type(setup.getByTestId('ms-hb-table'), 'src.hb')
    expect(setup.getByTestId('ms-hb-error')).toHaveTextContent(/SCHEMA\.TABLE in upper case/)
    expect(setup.getByTestId('ms-create')).toHaveAttribute('aria-disabled', 'true')
    await user.clear(setup.getByTestId('ms-hb-table'))
    await user.type(setup.getByTestId('ms-hb-table'), 'SRC.KINGRES_HB')
    await user.type(setup.getByTestId('ms-hb-seconds'), '3')
    const hb = within(setup.getByTestId('ms-heartbeat'))
    expect(
      hb.getByText(
        /CREATE TABLE SRC\.KINGRES_HB \(ID INTEGER NOT NULL PRIMARY KEY, TS TIMESTAMP NOT NULL\);/,
      ),
    ).toBeInTheDocument()
    expect(hb.getByText(/CALL ASNCDC\.ADDTABLE\('SRC', 'KINGRES_HB'\)/)).toBeInTheDocument()
    expect(hb.getByText(/connector_writes:db2/)).toBeInTheDocument()
    await user.click(setup.getByTestId('ms-create'))
    expect(await setup.findByTestId('ms-ack-connector_writes:db2')).toBeInTheDocument()
    const created = bodies.find((b) => b.path.endsWith('/cdc/mirrors'))!
    expect(created.body).toMatchObject({
      options: { heartbeatTable: 'SRC.KINGRES_HB', heartbeatTableSeconds: 3 },
    })
  })

  it('shows no heartbeat fields for a source that is not Db2', async () => {
    const user = userEvent.setup()
    const setup = await toStep(user, 'postgres')
    await user.click(setup.getByTestId('ms-next-2'))
    expect(setup.queryByTestId('ms-heartbeat')).toBeNull()
  })

  it('says the note about a reference table in step 2 when one is chosen', async () => {
    const user = userEvent.setup()
    const setup = await toStep(user, 'postgres')
    expect(setup.queryByTestId('cdc-reference-note')).toBeNull()
    await user.selectOptions(setup.getByTestId('ms-kind-0'), 'reference')
    expect(setup.getByTestId('cdc-reference-note')).toHaveTextContent(
      /a reference table is protected only by its privileges: no trigger can be made on it.*pg_write_all_data.*a mirrored reference table can be written by a role/i,
    )
  })

  it('refuses an empty step 2 in words', async () => {
    const user = userEvent.setup()
    getState().settings.cdc!.enabled = true
    await renderApp('/mirrors')
    await user.click(await screen.findByTestId('mirrors-setup'))
    const setup = within(await screen.findByTestId('mirror-setup'))
    expect(setup.getByTestId('ms-next-1')).toHaveAttribute('aria-disabled', 'true')
    await user.click(setup.getByTestId('ms-add-source'))
    expect(setup.getByTestId('source-form')).toBeInTheDocument()
  })
})

describe('the report of the preflight as the server writes it', () => {
  it('reads the list of items into blockers, acknowledgements and notes, with the code the start names', () => {
    const r = readPreflight({
      options: {},
      preflight: {
        digest: 'd1',
        items: [
          {
            id: 'source_not_ready:heartbeat_table_missing',
            severity: 'blocker',
            subject: 'SRC.HB',
            text: 'The heartbeat table SRC.HB does not exist. CREATE TABLE SRC.HB (...)',
          },
          { id: 'connector_writes:db2', severity: 'acknowledge', text: 'writes one row' },
          { id: 'insert_only', severity: 'acknowledge', subject: 'SRC.T', text: 'no key' },
          { id: 'heartbeat_not_set', severity: 'note', text: 'no heartbeat table' },
        ],
        methods: {},
      },
    })
    expect(r?.digest).toBe('d1')
    expect(r?.blockers.map((b) => b.code)).toEqual(['source_not_ready:heartbeat_table_missing'])
    expect(r?.blockers[0]?.text).toMatch(/CREATE TABLE SRC\.HB/)
    expect(r?.acknowledgements.map((a) => a.code)).toEqual([
      'connector_writes:db2',
      'insert_only:SRC.T',
    ])
    expect(r?.notes).toEqual(['no heartbeat table'])
  })
})
