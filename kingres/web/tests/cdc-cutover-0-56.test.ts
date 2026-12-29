// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The cutover page (contract 0.55.0, phase 25, decision P25-7): five saved steps, the confirmation texts that the server requires
// (exactly), the refusal of a wrong text, the failure at the level with its reason, the cancel, and the words that the product cannot stop
// the writers and that the time of the verification is the time the writers stay stopped. The mock refuses as the server does.
import { beforeEach, describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { getState } from '@/mocks/http'
import { cdcOf, cdcPlant, seedMirror } from '@/mocks/cdc'
import { readPlan } from '@/lib/cdc'
import { endpoints } from '@/api/endpoints'
import { mockServer } from '@/mocks/server'
import { renderApp } from './helpers'

const requests: { method: string; path: string; body: Record<string, unknown> | null }[] = []
mockServer.events.on('request:start', async ({ request }) => {
  const path = new URL(request.url).pathname
  if (request.method !== 'GET' && path.includes('/cdc/'))
    requests.push({
      method: request.method,
      path,
      body: (await request
        .clone()
        .json()
        .catch(() => null)) as Record<string, unknown> | null,
    })
})
beforeEach(() => {
  requests.length = 0
  cdcPlant.cutoverFail = null
  cdcPlant.generatedColumn = false
})
const rec = (id: number) => cdcOf(getState()).mirrors.find((x) => x.m.mirrorId === id)!
const page = async () => within(await screen.findByTestId('cutover-page'))

async function planned(user: ReturnType<typeof userEvent.setup>) {
  const { mirrorId } = seedMirror(getState())
  await renderApp(`/mirrors/${mirrorId}/cutover`)
  const p = await page()
  await user.click(await p.findByTestId('cutover-plan'))
  await p.findByTestId('cutover-plan-report')
  return { mirrorId, p }
}

describe('the cutover page', () => {
  it('says plainly that the product cannot stop the writers and that the verification time is the time they stay stopped', async () => {
    const user = userEvent.setup()
    const { p } = await planned(user)
    expect(p.getByTestId('cutover-warning')).toHaveTextContent(
      /cannot stop the writers of the source.*the time of the verification is the time the writers stay stopped.*no choice of verification level skips the verification/is,
    )
    expect(p.getByTestId('cutover-estimate')).toHaveTextContent(
      /that is the time the writers stay stopped/i,
    )
    expect(p.getByText(/the product runs none of them/i)).toBeInTheDocument()
  })

  it('shows the column defaults that are set, before the confirmation', async () => {
    const user = userEvent.setup()
    const { p } = await planned(user)
    expect(p.getByTestId('cutover-defaults')).toHaveTextContent(
      /public\.orders\.status: 'new'::text/,
    )
  })

  it('reads a plan of an older release as saying nothing about the defaults', () => {
    const old = readPlan({ plan: { notCarried: [] } })
    expect(old.defaultsPlanned).toBe(false)
    expect(old.columnDefaults).toEqual([])
  })

  it('goes through the five steps with the exact texts and ends with a finished mirror', async () => {
    const user = userEvent.setup()
    const { mirrorId, p } = await planned(user)
    expect(p.getByTestId('cutover-plan-report')).toHaveTextContent(
      /orders_customer_fk: will be made/i,
    )
    expect(p.getByTestId('cutover-plan-report')).toHaveTextContent(
      /public\.orders_id_seq: set to 4100/i,
    )

    // step 1 -> 2
    await user.selectOptions(p.getByTestId('cutover-level'), 'checksums')
    await user.clear(p.getByTestId('cutover-owner'))
    await user.type(p.getByTestId('cutover-owner'), 'app_rw')
    await user.click(p.getByTestId('cutover-next-1'))

    // step 2: the sentence is typed; a wrong text keeps the button off
    const start = await p.findByTestId('cutover-start')
    expect(start).toHaveAttribute('aria-disabled', 'true')
    const box = p.getByLabelText(/type .*the writers of the source are stopped/i)
    await user.type(box, 'the writers are stopped')
    await user.click(start)
    expect(requests.filter((r) => r.path.endsWith('/cutover'))).toHaveLength(0)
    await user.clear(box)
    await user.type(box, 'the writers of the source are stopped')
    await user.click(start)

    // steps 3 and 4 happen on the server; step 5 waits for the finish
    const finish = await p.findByTestId('cutover-finish')
    await waitFor(() => expect(finish).not.toHaveAttribute('aria-disabled', 'true'))
    expect(requests.find((r) => r.path.endsWith('/cutover'))!.body).toMatchObject({
      confirm: 'the writers of the source are stopped',
      verification: 'checksums',
      owner: 'app_rw',
    })
    expect(rec(mirrorId).m.state).toBe('cutover')
    expect(await p.findByTestId('cutover-step-4')).toHaveTextContent(/public\.orders.*equal/is)
    expect(p.getByTestId('cutover-step-5')).toHaveTextContent(/cannot be undone/i)

    // step 5: a second sentence
    await user.click(finish)
    const d = within(await screen.findByRole('dialog'))
    const go = d.getByRole('button', { name: /^finish the mirror$/i })
    expect(go).toBeDisabled()
    await user.type(
      d.getByLabelText(/type .*finish the mirror: this cannot be undone/i),
      'finish the mirror: this cannot be undone',
    )
    await user.click(go)
    expect(await p.findByTestId('cutover-finished')).toBeInTheDocument()
    expect(requests.find((r) => r.path.endsWith('/finish'))!.body).toEqual({
      confirm: 'finish the mirror: this cannot be undone',
      owner: 'app_rw',
    })
    expect(rec(mirrorId).m.state).toBe('finished')
  })

  it('names a generated column whose values are not carried and asks for it at every level', async () => {
    cdcPlant.generatedColumn = true
    const user = userEvent.setup()
    const { p } = await planned(user)
    expect(p.getByTestId('cutover-generated')).toHaveTextContent(
      /public\.orders\.total: PostgreSQL 17 does not publish it/,
    )
    await user.click(p.getByTestId('cutover-next-1'))
    await p.findByTestId('cutover-start')
    expect(
      p.getByText(/acknowledge first: generated_not_carried:public\.orders\.total/i),
    ).toBeInTheDocument()
  })

  it('needs the acknowledgement of a level that only counts rows', async () => {
    const user = userEvent.setup()
    const { p } = await planned(user)
    await user.selectOptions(p.getByTestId('cutover-level'), 'counts')
    expect(p.getByTestId('cutover-ack-verification_counts_only')).not.toBeChecked()
    await user.click(p.getByTestId('cutover-next-1'))
    await p.findByTestId('cutover-start')
    expect(p.getByText(/acknowledge first: verification_counts_only/i)).toBeInTheDocument()
    await user.type(
      p.getByLabelText(/type .*the writers of the source are stopped/i),
      'the writers of the source are stopped',
    )
    expect(p.getByTestId('cutover-start')).toHaveAttribute('aria-disabled', 'true')
  })

  it('says why the level was not reached when a writer is still active, and lets the person cancel back to streaming', async () => {
    cdcPlant.cutoverFail = 'writers_active'
    const user = userEvent.setup()
    const { mirrorId, p } = await planned(user)
    await user.click(p.getByTestId('cutover-next-1'))
    await user.type(
      await p.findByLabelText(/type .*the writers of the source are stopped/i),
      'the writers of the source are stopped',
    )
    await user.click(p.getByTestId('cutover-start'))
    expect(await p.findByTestId('cutover-reason')).toHaveTextContent(
      /writers_active.*still running/is,
    )
    await user.click(p.getByTestId('cutover-cancel'))
    const d = within(await screen.findByRole('dialog'))
    await user.click(d.getByRole('button', { name: /^cancel the cutover$/i }))
    await waitFor(() => expect(rec(mirrorId).m.state).toBe('streaming'))
  })

  it('does not let kingres_ops start anything: the buttons need kingres_admin', async () => {
    const { mirrorId } = seedMirror(getState())
    await renderApp(`/mirrors/${mirrorId}/cutover`, { user: 'ops' })
    const p = await page()
    const plan = await p.findByTestId('cutover-plan')
    expect(plan).toHaveAttribute('aria-disabled', 'true')
    expect(plan).toHaveTextContent(/requires the kingres_admin cluster role/i)
    await userEvent.setup().click(plan)
    expect(requests).toHaveLength(0)
  })
})

describe('the mock refuses as the server does', () => {
  async function signedIn() {
    const { mirrorId } = seedMirror(getState())
    await renderApp('/dashboard')
    return mirrorId
  }
  const refused = async (p: Promise<unknown>) =>
    p.then(
      () => null,
      (e: { code?: string }) => e.code ?? 'error',
    )

  it('answers 403 cdc_disabled while the switch is off', async () => {
    await renderApp('/dashboard')
    expect(await refused(endpoints.listCdcMirrors())).toBe('cdc_disabled')
    expect(await refused(endpoints.listCdcServers())).toBe('cdc_disabled')
  })

  it('refuses a wrong confirmation text of every operation that has one', async () => {
    const id = await signedIn()
    expect(await refused(endpoints.stopCdcMirror(id, { tables: 'keep', confirm: 'stop' }))).toBe(
      'validation_failed',
    )
    expect(
      await refused(endpoints.resnapshotCdcMirror(id, { confirm: 'again', acknowledge: [] })),
    ).toBe('validation_failed')
    expect(await refused(endpoints.repairCdcMirrorGuard(id, { confirm: 'x' }))).toBe(
      'validation_failed',
    )
    expect(
      await refused(
        endpoints.releaseCdcMirrorTables({ databaseName: 'shop', tables: ['a.b'], confirm: 'x' }),
      ),
    ).toBe('validation_failed')
    expect(
      await refused(
        endpoints.cutoverCdcMirror(id, {
          confirm: 'x',
          planDigest: 'p',
          verification: 'keys',
          owner: 'admin',
        }),
      ),
    ).toBe('validation_failed')
    expect(await refused(endpoints.finishCdcMirror(id, { confirm: 'x', owner: 'admin' }))).toBe(
      'validation_failed',
    )
  })

  it('refuses a copy again without the acknowledgement of each table, and a finish outside a ready cutover', async () => {
    const id = await signedIn()
    expect(
      await refused(
        endpoints.resnapshotCdcMirror(id, { confirm: 'copy the tables again', acknowledge: [] }),
      ),
    ).toBe('ack_required')
    expect(
      await refused(
        endpoints.finishCdcMirror(id, {
          confirm: 'finish the mirror: this cannot be undone',
          owner: 'admin',
        }),
      ),
    ).toBe('cutover_not_ready')
  })

  it('answers 409 mirror_active for a running mirror that is changed or deleted, and source_in_use for its source', async () => {
    const id = await signedIn()
    expect(await refused(endpoints.deleteCdcMirror(id))).toBe('mirror_active')
    expect(await refused(endpoints.deleteCdcSource(1))).toBe('source_in_use')
    expect(await refused(endpoints.updateCdcMirrorSettings(id, { onTruncate: 'apply' }))).toBeNull()
  })

  it('refuses to drop a database that a mirror targets, in any state, and drops it once the mirror is deleted', async () => {
    const { mirrorId } = seedMirror(getState(), { state: 'stopped' })
    await renderApp('/dashboard')
    expect(await refused(endpoints.dropDatabase('shop'))).toBe('mirror_targets_database')
    await endpoints.deleteCdcMirror(mirrorId)
    await waitFor(async () => expect(await refused(endpoints.dropDatabase('shop'))).toBeNull())
  })

  it('refuses the settings of a mirror that is not running (settings_not_applicable) and an empty change', async () => {
    const { mirrorId } = seedMirror(getState(), { state: 'draft' })
    await renderApp('/dashboard')
    expect(
      await refused(endpoints.updateCdcMirrorSettings(mirrorId, { onTruncate: 'apply' })),
    ).toBe('settings_not_applicable')
    expect(await refused(endpoints.updateCdcMirrorSettings(mirrorId, {}))).toBe('validation_failed')
  })

  it('refuses a retry of a table that skipped events, and an apply of a truncate that is not there', async () => {
    const id = await signedIn()
    rec(id).tables[0]!.skippedEvents = 3
    expect(await refused(endpoints.retryCdcTable(id, 'public', 'orders'))).toBe(
      'resnapshot_required',
    )
    expect(await refused(endpoints.applyCdcTruncate(id, 'public', 'orders'))).toBe(
      'not_blocked_by_truncate',
    )
  })
})
