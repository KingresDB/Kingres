// SPDX-License-Identifier: AGPL-3.0-only
// Copyright (c) 2026, RooyeKhat Media Co
//
// The fifth review of the console: the forced clear of the upgrade state is offered behind an opt-in, the Warm-up settings have labels and units and keep a
// draft across a re-read, an emptied number field is not sent as '', and the defects found on the Ledger, Backup, Settings, Servers, Databases and Table pages.
import { describe, expect, it } from 'vitest'
import { screen, waitFor, within } from '@testing-library/vue'
import userEvent from '@testing-library/user-event'
import { http, HttpResponse } from 'msw'
import { getState } from '@/mocks/http'
import { mockServer } from '@/mocks/server'
import { warmupOf } from '@/mocks/warmup'
import { upgradeOf } from '@/mocks/upgrade'
import { renderApp, settled } from './helpers'

const API = '*/api/v1'

function switchOn(): void {
  warmupOf(getState()).settings.enabled = true
}

describe('Upgrade: the forced clear', () => {
  it('is offered behind an opt-in and sends force, the typed version and the servers left out', async () => {
    const u = upgradeOf(getState())
    u.state = 'mixed'
    u.target = '0.3.0'
    const bodies: unknown[] = []
    mockServer.use(
      http.post(`${API}/upgrade/state/clear`, async ({ request }) => {
        bodies.push(await request.json())
        return HttpResponse.json({ state: 'none', servers: [] })
      }),
    )
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    await user.click(await screen.findByTestId('upgrade-clear'))
    const dialog = await screen.findByRole('dialog')
    const confirm = within(dialog).getByTestId('upgrade-clear-confirm')
    // not on by itself: the plain clear stays the way
    expect(within(dialog).queryByTestId('upgrade-force-box')).not.toBeInTheDocument()
    await user.click(within(dialog).getByTestId('upgrade-force'))
    const box = within(dialog).getByTestId('upgrade-force-box')
    expect(confirm).toBeDisabled()
    await user.type(within(box).getByTestId('upgrade-force-extra'), 'gone-1, gone-2')
    expect(confirm).toBeDisabled()
    await user.type(within(box).getByRole('textbox', { name: /type/i }), '0.3.0')
    await waitFor(() => expect(confirm).toBeEnabled())
    await user.click(confirm)
    await waitFor(() => expect(bodies).toHaveLength(1))
    expect(bodies[0]).toEqual({ force: true, confirm: '0.3.0', servers: ['gone-1', 'gone-2'] })
  })

  it('sends an empty body when the opt-in is not ticked', async () => {
    const u = upgradeOf(getState())
    u.state = 'mixed'
    u.target = '0.3.0'
    const bodies: unknown[] = []
    mockServer.use(
      http.post(`${API}/upgrade/state/clear`, async ({ request }) => {
        bodies.push(await request.text())
        return HttpResponse.json({ state: 'none', servers: [] })
      }),
    )
    const user = userEvent.setup()
    await renderApp('/settings/upgrade')
    await user.click(await screen.findByTestId('upgrade-clear'))
    const dialog = await screen.findByRole('dialog')
    await user.click(within(dialog).getByTestId('upgrade-clear-confirm'))
    await waitFor(() => expect(bodies).toHaveLength(1))
    expect(String(bodies[0])).not.toContain('force')
  })
})

describe('Warm-up settings', () => {
  it('shows a label and a unit and keeps the key as secondary text', async () => {
    switchOn()
    await renderApp('/warmup?tab=settings')
    const field = await screen.findByLabelText('Read rate of one instance', {}, { timeout: 30_000 })
    expect(field).toHaveAttribute('id', 'ws-limits.readLimitMegabytesPerSecond')
    expect(screen.getByTestId('unit-limits.readLimitMegabytesPerSecond')).toHaveTextContent(
      'MB per second',
    )
    expect(screen.getByTestId('key-limits.readLimitMegabytesPerSecond')).toHaveTextContent(
      'limits.readLimitMegabytesPerSecond',
    )
  })

  it('keeps an edit across a re-read and tells when the server value moved under it', async () => {
    switchOn()
    const user = userEvent.setup()
    const harness = await renderApp('/warmup?tab=settings')
    const edited = await screen.findByLabelText(
      'Read rate of one instance',
      {},
      { timeout: 30_000 },
    )
    const untouched = screen.getByLabelText('Length of a slice') as HTMLInputElement
    const sliceBefore = untouched.value
    await user.clear(edited)
    await user.type(edited, '7')
    // another administrator saves a new read rate and a new slice
    const w = warmupOf(getState())
    w.settings.limits.readLimitMegabytesPerSecond = 99
    w.settings.limits.sliceMillis = Number(sliceBefore) + 100
    ;(w.settings as { generation: number }).generation += 1
    await harness.queryClient.invalidateQueries({ queryKey: ['warmup'] })
    await waitFor(() =>
      expect(screen.getByLabelText('Length of a slice')).toHaveValue(Number(sliceBefore) + 100),
    )
    expect(screen.getByLabelText('Read rate of one instance')).toHaveValue(7)
    const note = await screen.findByTestId('moved-limits.readLimitMegabytesPerSecond')
    expect(note).toHaveTextContent('99')
    expect(screen.getByTestId('settings-save')).toHaveTextContent('Save 1 change(s)')
    await user.click(within(note).getByRole('button', { name: /use 99/i }))
    expect(screen.getByLabelText('Read rate of one instance')).toHaveValue(99)
    expect(screen.queryByTestId('moved-limits.readLimitMegabytesPerSecond')).not.toBeInTheDocument()
  })

  it('says why an emptied number cannot be saved', async () => {
    switchOn()
    const user = userEvent.setup()
    await renderApp('/warmup?tab=settings')
    const field = await screen.findByLabelText('Length of a slice', {}, { timeout: 30_000 })
    await user.clear(field)
    expect(screen.getByTestId('empty-limits.sliceMillis')).toHaveTextContent(/enter a number/i)
    expect(screen.getByTestId('settings-save')).toHaveAttribute('aria-disabled', 'true')
  })
})

describe('an emptied number is not sent as an empty string', () => {
  it('the automatic rebalance card names the field and sends nothing', async () => {
    const sent: unknown[] = []
    mockServer.use(
      http.patch(`${API}/cluster/settings`, async ({ request }) => {
        sent.push(await request.json())
        return HttpResponse.json({}, { status: 400 })
      }),
    )
    const user = userEvent.setup()
    await renderApp('/rebalance')
    await settled()
    const card = await screen.findByTestId('automatic-card')
    await user.click(within(card).getByTestId('auto-edit'))
    const form = await within(card).findByTestId('auto-form')
    const threshold = within(form).getByLabelText('Threshold')
    await user.clear(threshold)
    await user.click(within(form).getByRole('button', { name: /save settings/i }))
    expect(
      await within(form).findByText(/above 0 and at most 1/i, { selector: '.error' }),
    ).toBeInTheDocument()
    expect(sent).toHaveLength(0)
  })

  it('the settings page refuses an emptied replica count before sending', async () => {
    const sent: unknown[] = []
    mockServer.use(
      http.patch(`${API}/cluster/settings`, async ({ request }) => {
        sent.push(await request.json())
        return HttpResponse.json({}, { status: 400 })
      }),
    )
    const user = userEvent.setup()
    await renderApp('/settings')
    const field = await screen.findByLabelText(/replica/i, { selector: 'input' })
    await user.clear(field)
    await user.click(screen.getByRole('button', { name: /save settings/i }))
    expect(await screen.findByText(/replica count must be a whole number/i)).toBeInTheDocument()
    expect(sent).toHaveLength(0)
  })

  it('the mirroring settings: Reset puts every field back, not only the switch', async () => {
    const user = userEvent.setup()
    await renderApp('/settings')
    const card = await screen.findByTestId('cdc-settings')
    const field = within(card).getByLabelText(/mirrors at once/i) as HTMLInputElement
    const before = field.value
    await user.clear(field)
    await user.type(field, '9')
    expect(field.value).toBe('9')
    await user.click(within(card).getByRole('button', { name: /^reset$/i }))
    await waitFor(() => expect(field.value).toBe(before))
  })
})

describe('the Servers, Databases and Table pages', () => {
  it('a choice made for one server does not carry over to the next one', async () => {
    const user = userEvent.setup()
    const harness = await renderApp('/servers')
    await settled()
    const ids = getState().servers.map((s) => s.id)
    expect(ids.length).toBeGreaterThan(1)
    await harness.router.push(`/servers/${ids[0]}`)
    const hold = (await screen.findAllByRole('checkbox')).find((c) =>
      /hold|bucket|shard/i.test(c.closest('label')?.textContent ?? ''),
    )
    expect(hold).toBeDefined()
    await user.click(hold!)
    await harness.router.push(`/servers/${ids[1]}`)
    await waitFor(() => expect(harness.router.currentRoute.value.params.id).toBe(ids[1]))
    await settled()
    const holdNow = screen
      .getAllByRole('checkbox')
      .find((c) => /hold|bucket|shard/i.test(c.closest('label')?.textContent ?? ''))
    expect((holdNow as HTMLInputElement).checked).toBe(
      getState().servers[1]!.shouldHaveShards !== false,
    )
  })
})
