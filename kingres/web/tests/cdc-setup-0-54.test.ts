// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The guided set-up of a mirror (contract 0.54.0, phase 25): the source is saved and tested, the tables are named, the choices are made
// (with the truncate default "block"), the preflight report is read with its blockers and acknowledgements, and the mirror starts only with
// the digest of the report that was read and every acknowledgement given.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { cdcOf, cdcPlant, seedMirror } from '@/mocks/cdc'
import { mockServer } from '@/mocks/server'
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

async function toStep(user: ReturnType<typeof userEvent.setup>, kind: 'postgres' | 'sqlserver') {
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
  await user.type(setup.getByTestId('ms-target'), 'shopcopy')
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
      databaseName: 'shopcopy',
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

  it('asks for the acknowledgement truncate_not_seen for a connector that reports no truncates', async () => {
    const user = userEvent.setup()
    const setup = await toStep(user, 'sqlserver')
    await user.click(setup.getByTestId('ms-next-2'))
    await user.click(setup.getByTestId('ms-create'))
    expect(await setup.findByTestId('ms-ack-truncate_not_seen')).toBeInTheDocument()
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
