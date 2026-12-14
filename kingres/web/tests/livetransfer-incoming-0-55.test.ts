// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The incoming transfers in the console (contract 0.55.0, phase 24): the source is read before anything is started, the report asks for its
// acknowledgements, the distribution proposal can be changed per table, the progress shows the path of each table with its reason, and the
// cutover needs the confirmation text and offers no way to skip the verification.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { blockedSource } from '@/mocks/livetransfer'
import { mockServer } from '@/mocks/server'
import { renderApp } from './helpers'

const bodies: { path: string; body: Record<string, unknown> }[] = []
mockServer.events.on('request:start', async ({ request }) => {
  const path = new URL(request.url).pathname
  if (request.method === 'POST' && path.includes('/live-transfers'))
    bodies.push({
      path,
      body: JSON.parse((await request.clone().text()) || '{}') as Record<string, unknown>,
    })
})
beforeEach(() => {
  bodies.length = 0
  blockedSource.on = false
})

function seed(state?: 'streaming' | 'copying') {
  const s = getState()
  s.settings.liveTransfer!.enabled = true
  s.liveConnections.push({
    connectionId: 7,
    name: 'old-pg',
    purpose: 'source',
    singleUse: false,
    host: 'old.example.org',
    port: 5432,
    databaseName: 'shop',
    userName: 'kingres_read',
    sslmode: 'verify-full',
    hasPassword: true,
    hasClientCertificate: false,
    rootCertificateDigest: null,
    createdBy: 'alice',
    createdAt: '2026-12-03T09:00:00Z',
    lastTest: null,
  })
  s.nextLiveConnection = 8
  if (state) {
    const now = '2026-12-03T09:00:00Z'
    s.liveTransfers.push({
      transferId: 1,
      direction: 'in',
      mode: null,
      databaseName: 'shop',
      connectionId: 7,
      state,
      stateDetail: null,
      createdBy: 'alice',
      createdAt: now,
      updatedAt: now,
      expiresAt: null,
    })
    s.nextLiveTransfer = 2
  }
}
const panel = async () => within(await screen.findByTestId('incoming-transfers'))

async function readSource(user: ReturnType<typeof userEvent.setup>) {
  await user.click((await panel()).getByTestId('it-start'))
  const d = within(await screen.findByRole('dialog'))
  await user.type(d.getByLabelText(/^new database/i), 'shop')
  await user.selectOptions(d.getByLabelText(/^source \*/i), 'old-pg')
  await user.click(d.getByTestId('it-read'))
  await d.findByTestId('it-tables')
  return d
}

describe('the incoming transfers in the console', () => {
  it('is not on the page while the switch is off', async () => {
    await renderApp('/settings')
    await screen.findByTestId('live-transfer-settings')
    expect(screen.queryByTestId('incoming-transfers')).not.toBeInTheDocument()
  })

  it('starts only after the open acknowledgement is ticked, and sends the choices and the digest', async () => {
    seed()
    const user = userEvent.setup()
    await renderApp('/settings')
    const d = await readSource(user)
    expect(d.getByTestId('it-save')).toBeDisabled()
    await user.click(d.getByTestId('it-ack-insert_only:public.audit_log'))
    expect(d.getByTestId('it-save')).toBeEnabled()
    // change the proposal: the lines table becomes a local table
    await user.selectOptions(d.getByLabelText('Kind of public.order_lines'), 'local')
    await user.click(d.getByLabelText('Leave out public.countries'))
    await user.click(d.getByTestId('it-save'))
    expect(await screen.findByTestId('it-row-1')).toHaveTextContent('shop')
    const sent = bodies.at(-1)!
    expect(sent.path).toBe('/api/v1/live-transfers/incoming')
    expect(sent.body).toMatchObject({
      databaseName: 'shop',
      connectionId: 7,
      acknowledge: ['insert_only:public.audit_log'],
      preflightDigest: 'mock-digest-1',
    })
    const tables = sent.body.tables as { name: string; kind?: string; excluded?: boolean }[]
    expect(tables.find((t) => t.name === 'order_lines')?.kind).toBe('local')
    expect(tables.find((t) => t.name === 'countries')?.excluded).toBe(true)
    expect(tables.find((t) => t.name === 'orders')).toMatchObject({
      kind: 'distributed',
      distribution: { column: 'id' },
    })
  })

  it('shows a blocker with its statement and does not allow the start', async () => {
    seed()
    blockedSource.on = true
    const user = userEvent.setup()
    await renderApp('/settings')
    const d = await readSource(user)
    expect(d.getByText(/wal_level is replica/)).toBeInTheDocument()
    expect(d.getByText(/ALTER SYSTEM SET wal_level = logical/)).toBeInTheDocument()
    await user.click(d.getByTestId('it-ack-insert_only:public.audit_log'))
    expect(d.getByTestId('it-save')).toBeDisabled()
  })

  it('shows the path of each table with its reason, and the lag', async () => {
    seed('streaming')
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click(await screen.findByTestId('it-report-1'))
    const p = within(await screen.findByTestId('it-progress'))
    expect(await p.findByText(/because referenced_by_foreign_key/)).toBeInTheDocument()
    expect(p.getAllByText(/rowwise/).length).toBeGreaterThan(0)
    expect(p.getByTestId('it-lag')).toHaveTextContent('4096 bytes')
  })

  it('cuts over only with the confirmation text, says that checksums are downtime, and has no way to skip', async () => {
    seed('streaming')
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click(await screen.findByTestId('it-cutover-1'))
    const d = within(await screen.findByRole('dialog'))
    expect(d.queryByLabelText(/none|skip/i)).not.toBeInTheDocument()
    await user.click(d.getByTestId('it-v-checksums'))
    expect(d.getByText(/that time is downtime/i)).toBeInTheDocument()
    const go = d.getByRole('button', { name: /^cut over$/i })
    expect(go).toBeDisabled()
    const confirmBox = d.getAllByRole('textbox').find((e) => e.dataset.testid !== 'it-notvalid')!
    await user.type(confirmBox, 'the writers of the source are stopped')
    expect(go).toBeEnabled()
    await user.click(go)
    await waitFor(() => expect(screen.getByTestId('it-state-1')).toHaveTextContent('cutover'))
    expect(bodies.at(-1)).toEqual({
      path: '/api/v1/live-transfers/1/cutover',
      body: { confirm: 'the writers of the source are stopped', verification: 'checksums' },
    })
  })

  it('does not offer the cutover before the transfer is streaming', async () => {
    seed('copying')
    await renderApp('/settings')
    expect(await screen.findByTestId('it-cutover-1')).toHaveAttribute('aria-disabled', 'true')
  })

  it('pauses a streaming transfer and resumes it, and sends the keys that may stay NOT VALID with the cutover', async () => {
    seed('streaming')
    const user = userEvent.setup()
    await renderApp('/settings')
    await user.click(await screen.findByTestId('it-pause-1'))
    await waitFor(() => expect(screen.getByTestId('it-state-1')).toHaveTextContent('paused'))
    expect(bodies.at(-1)?.path).toBe('/api/v1/live-transfers/1/pause')
    await user.click(await screen.findByTestId('it-resume-1'))
    await waitFor(() => expect(screen.getByTestId('it-state-1')).toHaveTextContent('streaming'))
    expect(bodies.at(-1)?.path).toBe('/api/v1/live-transfers/1/resume')

    await user.click(screen.getByTestId('it-cutover-1'))
    const d = within(await screen.findByRole('dialog'))
    await user.type(d.getByTestId('it-notvalid'), 'ib_a_id_fkey')
    const confirmBox = d.getAllByRole('textbox').find((e) => e.dataset.testid !== 'it-notvalid')!
    await user.type(confirmBox, 'the writers of the source are stopped')
    await user.click(d.getByRole('button', { name: /^cut over$/i }))
    await waitFor(() => expect(screen.getByTestId('it-state-1')).toHaveTextContent('cutover'))
    expect(bodies.at(-1)?.body.acknowledge).toEqual(['not_valid_constraints:ib_a_id_fkey'])
  })
})
